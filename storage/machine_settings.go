package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

// DefaultMaxTaskAgents is the task agent limit of a machine with no saved entry.
const DefaultMaxTaskAgents = 50

const machineSettingsKey = "machines.task_agents"

var ErrMachineSettingInput = errors.New("invalid machine settings")

// MachineSetting is one entry of the fleet's ordered machine list. The list
// order is the assignment ranking: the first machine is preferred.
type MachineSetting struct {
	Hostname      string `json:"hostname"`
	MaxTaskAgents int    `json:"max_task_agents"`
}

// busyTaskCondition selects the tasks that occupy their owner's session.
const busyTaskCondition = `(status IN ('in_progress','stalled') OR (status='todo' AND EXISTS(SELECT 1 FROM assignment_offers o WHERE o.task_id=tasks.id))) AND owner_origin_json IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM task_questions q WHERE q.task_id=tasks.id AND q.answered_at IS NULL)`

func validateMachineSettings(settings []MachineSetting) ([]MachineSetting, error) {
	if len(settings) > 1000 {
		return nil, fmt.Errorf("%w: at most 1000 machines", ErrMachineSettingInput)
	}
	clean := make([]MachineSetting, 0, len(settings))
	seen := make(map[string]bool, len(settings))
	for _, setting := range settings {
		setting.Hostname = strings.TrimSpace(setting.Hostname)
		if setting.Hostname == "" || len(setting.Hostname) > 128 || strings.IndexFunc(setting.Hostname, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("%w: hostname must be 1 to 128 bytes with no control characters", ErrMachineSettingInput)
		}
		key := strings.ToLower(setting.Hostname)
		if seen[key] {
			return nil, fmt.Errorf("%w: duplicate hostname %q", ErrMachineSettingInput, setting.Hostname)
		}
		seen[key] = true
		if setting.MaxTaskAgents < 1 || setting.MaxTaskAgents > 1000 {
			return nil, fmt.Errorf("%w: max_task_agents for %q must be from 1 through 1000", ErrMachineSettingInput, setting.Hostname)
		}
		clean = append(clean, setting)
	}
	return clean, nil
}

func readMachineSettings(ctx context.Context, q queryer) ([]MachineSetting, error) {
	var value string
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", machineSettingsKey).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return []MachineSetting{}, nil
	}
	if err != nil {
		return nil, err
	}
	settings := []MachineSetting{}
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("read machine settings: %w", err)
	}
	return settings, nil
}

func writeMachineSettings(ctx context.Context, tx *sql.Tx, settings []MachineSetting) error {
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, machineSettingsKey, string(encoded))
	return err
}

// MachineSettings returns the saved machine list in rank order.
func (s *Store) MachineSettings(ctx context.Context) ([]MachineSetting, error) {
	return readMachineSettings(ctx, s.db)
}

// SetMachineSettings replaces the saved machine list.
func (s *Store) SetMachineSettings(ctx context.Context, settings []MachineSetting) ([]MachineSetting, error) {
	clean, err := validateMachineSettings(settings)
	if err != nil {
		return nil, err
	}
	err = s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		return writeMachineSettings(ctx, tx, clean)
	})
	if err != nil {
		return nil, err
	}
	return clean, nil
}

// LowerMachineTaskAgentLimit lowers one machine's task agent limit and never
// raises it. An enrolled caller may only name a hostname that its own agents
// have reported. A machine with no saved entry is appended to the list.
func (s *Store) LowerMachineTaskAgentLimit(ctx context.Context, hostname string, limit int) (MachineSetting, error) {
	clean, err := validateMachineSettings([]MachineSetting{{Hostname: hostname, MaxTaskAgents: limit}})
	if err != nil {
		return MachineSetting{}, err
	}
	result := clean[0]
	err = s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		if machine := auth.EnrolledMachineID(ctx); machine != "" {
			owned, err := machineReportedHostname(ctx, tx, machine, result.Hostname)
			if err != nil {
				return err
			}
			if !owned {
				return ErrTaskOwnership
			}
		}
		settings, err := readMachineSettings(ctx, tx)
		if err != nil {
			return err
		}
		for i := range settings {
			if strings.EqualFold(settings[i].Hostname, result.Hostname) {
				if settings[i].MaxTaskAgents <= result.MaxTaskAgents {
					result = settings[i]
					return nil
				}
				settings[i].MaxTaskAgents = result.MaxTaskAgents
				result = settings[i]
				return writeMachineSettings(ctx, tx, settings)
			}
		}
		if result.MaxTaskAgents >= DefaultMaxTaskAgents {
			result.MaxTaskAgents = DefaultMaxTaskAgents
			return nil
		}
		return writeMachineSettings(ctx, tx, append(settings, result))
	})
	return result, err
}

// machineReportedHostname reports whether an agent registered to the enrolled
// machine has reported presence or a target registration under hostname.
func machineReportedHostname(ctx context.Context, q queryer, machine, hostname string) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.hostname FROM amux_presence_agents p JOIN amux_agents a ON a.id=p.agent_id
 WHERE a.machine_id=?1 AND p.hostname IS NOT NULL
 UNION SELECT r.hostname FROM task_target_presence r
 JOIN amux_agent_sessions s ON s.session_id=r.session_id AND s.project_ident=r.project_ident
 JOIN amux_agents a ON a.id=s.agent_id WHERE a.machine_id=?1 AND r.hostname IS NOT NULL`, machine)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var reported string
		if err := rows.Scan(&reported); err != nil {
			return false, err
		}
		if strings.EqualFold(strings.TrimSpace(reported), hostname) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// KnownMachineHostnames lists hostnames with live presence or a reported
// checkout, for machines that are not in the saved list yet.
func (s *Store) KnownMachineHostnames(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT hostname FROM amux_presence_agents WHERE hostname IS NOT NULL AND state!='gone'
 UNION SELECT hostname FROM `+goMachineCheckoutsTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []string{}
	seen := make(map[string]bool)
	for rows.Next() {
		var hostname string
		if err := rows.Scan(&hostname); err != nil {
			return nil, err
		}
		hostname = strings.TrimSpace(hostname)
		if key := strings.ToLower(hostname); hostname != "" && !seen[key] {
			seen[key] = true
			result = append(result, hostname)
		}
	}
	sort.Slice(result, func(i, j int) bool { return strings.ToLower(result[i]) < strings.ToLower(result[j]) })
	return result, rows.Err()
}

// machinePolicy answers rank and limit questions for one allocation pass.
// running counts busy tasks by lowercase hostname and is updated by the pass.
type machinePolicy struct {
	settings []MachineSetting
	index    map[string]int
	running  map[string]int
}

func readMachinePolicy(ctx context.Context, q queryer) (machinePolicy, error) {
	settings, err := readMachineSettings(ctx, q)
	if err != nil {
		return machinePolicy{}, err
	}
	policy := machinePolicy{settings: settings, index: make(map[string]int, len(settings)), running: make(map[string]int)}
	for i, setting := range settings {
		policy.index[strings.ToLower(setting.Hostname)] = i
	}
	// A task counts against the machine that last reported its owner session.
	// Chat agents never own tasks and are left out.
	rows, err := q.QueryContext(ctx, `SELECT COALESCE(
  (SELECT p.hostname FROM amux_presence_agents p WHERE p.session_id=b.session AND p.hostname IS NOT NULL ORDER BY p.seen_at DESC LIMIT 1),
  (SELECT r.hostname FROM task_target_presence r WHERE r.session_id=b.session AND r.hostname IS NOT NULL ORDER BY r.seen_at DESC LIMIT 1),
  ''),COUNT(*)
 FROM (SELECT json_extract(owner_origin_json,'$.session_id') AS session FROM tasks WHERE `+busyTaskCondition+`) b
 WHERE NOT EXISTS(SELECT 1 FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id WHERE s.session_id=b.session AND a.chat=1)
 GROUP BY 1`)
	if err != nil {
		return machinePolicy{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var hostname string
		var count int
		if err := rows.Scan(&hostname, &count); err != nil {
			return machinePolicy{}, err
		}
		policy.running[machineKey(&hostname)] += count
	}
	return policy, rows.Err()
}

func machineKey(hostname *string) string {
	if hostname == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(*hostname))
}

// rank is the list position of a machine. Unlisted machines share the rank
// after the last listed one.
func (p machinePolicy) rank(hostname *string) int {
	if i, ok := p.index[machineKey(hostname)]; ok {
		return i
	}
	return len(p.settings)
}

func (p machinePolicy) limit(hostname *string) int {
	if i, ok := p.index[machineKey(hostname)]; ok {
		return p.settings[i].MaxTaskAgents
	}
	return DefaultMaxTaskAgents
}

// free is the remaining task agent capacity of a machine. A session without
// a hostname cannot be attributed to a machine and is never limited.
func (p machinePolicy) free(hostname *string) int {
	key := machineKey(hostname)
	if key == "" {
		return DefaultMaxTaskAgents
	}
	if free := p.limit(hostname) - p.running[key]; free > 0 {
		return free
	}
	return 0
}
