package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/update"
)

func (a *Gateway) registerUpdateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/updates", a.updateOverview)
	mux.HandleFunc("POST /v1/updates", a.reportUpdate)
}

func (a *Gateway) updateOverview(w http.ResponseWriter, r *http.Request) {
	overview := update.Overview{AutoUpdate: config.GetServer().AutoUpdate, Installations: []update.Status{}, Events: []update.Status{}}
	saved, err := a.store.SettingsWithPrefix(r.Context(), controllers.UpdateStatusPrefix)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "update status unavailable")
		return
	}
	for _, raw := range saved {
		var status update.Status
		if json.Unmarshal([]byte(raw), &status) == nil {
			overview.Installations = append(overview.Installations, status)
		}
	}
	events, err := a.store.RecentRouterEvents(r.Context(), controllers.UpdateReportedID, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "update events unavailable")
		return
	}
	for _, event := range events {
		status := update.Status{At: event.EmittedAt}
		if json.Unmarshal(event.Payload, &status.Report) == nil {
			overview.Events = append(overview.Events, status)
		}
	}
	writeJSON(w, overview)
}

// reportUpdate commits a client's report before acknowledging it. A repeated
// report ID is acknowledged without a second record.
func (a *Gateway) reportUpdate(w http.ResponseWriter, r *http.Request) {
	if a.remote == nil || a.remote.ctx.Err() != nil {
		writeError(w, http.StatusServiceUnavailable, "event router is not running")
		return
	}
	var report update.Report
	if !readJSONRequest(w, r, &report, 8<<10) {
		return
	}
	if err := acceptUpdateReport(r.Context(), a.store, a.remote.registry, report); err != nil {
		if errors.Is(err, fism.ErrInvalidEvent) || errors.Is(err, fism.ErrUIDConflict) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "cannot save update report")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func acceptUpdateReport(ctx context.Context, store *storage.Store, registry *fism.Registry, report update.Report) error {
	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = store.AcceptObservation(ctx, registry, fism.EmitRequest{
		UID: report.ID, ID: controllers.UpdateReportedID, Version: 1, Source: "update:" + report.Role, Payload: payload,
	})
	return err
}
