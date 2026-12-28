package gateway

import (
	"errors"
	"net/http"

	"github.com/nitecon/amux/storage"
)

// machineSettingsWire is the ordered machine list. KnownHostnames names
// machines the server has seen, whether or not they are in the list.
type machineSettingsWire struct {
	Machines       []storage.MachineSetting `json:"machines"`
	KnownHostnames []string                 `json:"known_hostnames,omitempty"`
}

func (a *Gateway) registerMachineRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/machines", a.listMachineSettings)
	mux.HandleFunc("PUT /v1/machines", a.setMachineSettings)
	mux.HandleFunc("PUT /v1/machines/{hostname}/task-agent-limit", a.lowerMachineTaskAgentLimit)
}

func (a *Gateway) listMachineSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := a.store.MachineSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "machine settings unavailable")
		return
	}
	known, err := a.store.KnownMachineHostnames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "machine settings unavailable")
		return
	}
	writeJSON(w, machineSettingsWire{Machines: settings, KnownHostnames: known})
}

func (a *Gateway) setMachineSettings(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Machines *[]storage.MachineSetting `json:"machines"`
	}
	if !readJSONRequest(w, r, &request, 1<<20) {
		return
	}
	if request.Machines == nil {
		writeError(w, http.StatusBadRequest, "machines must be a list")
		return
	}
	settings, err := a.store.SetMachineSettings(r.Context(), *request.Machines)
	if err != nil {
		machineSettingError(w, err)
		return
	}
	writeJSON(w, machineSettingsWire{Machines: settings})
}

// lowerMachineTaskAgentLimit lets a machine reduce its own limit, for example
// when a provider refuses more concurrent sessions. It never raises a limit.
func (a *Gateway) lowerMachineTaskAgentLimit(w http.ResponseWriter, r *http.Request) {
	var request struct {
		MaxTaskAgents *int `json:"max_task_agents"`
	}
	if !readJSONRequest(w, r, &request, 65536) {
		return
	}
	if request.MaxTaskAgents == nil {
		writeError(w, http.StatusBadRequest, "max_task_agents must be a number")
		return
	}
	setting, err := a.store.LowerMachineTaskAgentLimit(r.Context(), r.PathValue("hostname"), *request.MaxTaskAgents)
	if err != nil {
		machineSettingError(w, err)
		return
	}
	writeJSON(w, setting)
}

func machineSettingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrMachineSettingInput):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, storage.ErrTaskOwnership):
		writeError(w, http.StatusForbidden, "a machine may only lower its own task agent limit")
	default:
		writeError(w, http.StatusInternalServerError, "machine settings update failed")
	}
}
