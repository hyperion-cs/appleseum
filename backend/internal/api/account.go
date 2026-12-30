package api

import (
	"net/http"
	"time"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/session"
	"appleseum/backend/internal/wire"
)

func (a *Server) health(*http.Request, visit) (wire.Health, error) { return wire.Health{Ok: true}, nil }

func (a *Server) state(r *http.Request, v visit) (wire.State, error) {
	locked := v.locked && a.cfg.Public && !v.actor.Service
	return v.space.State(r.Context(), locked)
}

func (a *Server) updateStatus(r *http.Request, _ visit) (wire.UpdateStatus, error) {
	if a.updates == nil {
		return wire.UpdateStatus{}, nil
	}
	return a.updates.Check(r.Context()), nil
}

func (a *Server) savePreferences(r *http.Request, v visit, input wire.PreferencesInput) (wire.Preferences, error) {
	return a.db.SavePreferences(r.Context(), v.space.Id, input)
}

// The sort key must be one its list offers to this requester.
func sortable(v visit, table wire.Table, sort string) error {
	if !v.actor.Scope().Sortable(table, sort) {
		return fault.InvalidRequest
	}
	return nil
}

func (a *Server) saveCatalogView(r *http.Request, v visit, view wire.CatalogView) (wire.Saved[wire.CatalogView], error) {
	if err := sortable(v, wire.CatalogTable, view.Sort); err != nil {
		return wire.Saved[wire.CatalogView]{}, err
	}
	// Apple reports no status for delisted apps, so that view cannot be sorted by it.
	if view.Delisted && view.Sort == "status" {
		view.Sort, view.Direction = "name", wire.Ascending
	}
	return a.db.SaveCatalogView(r.Context(), v.space.Id, view)
}

func (a *Server) saveStoreView(r *http.Request, v visit, view wire.StoreView) (wire.Saved[wire.StoreView], error) {
	if err := sortable(v, wire.StoreTable, view.Sort); err != nil {
		return wire.Saved[wire.StoreView]{}, err
	}
	return a.db.SaveStoreView(r.Context(), v.space.Id, view)
}

func (a *Server) saveLibraryView(r *http.Request, v visit, view wire.LibraryView) (wire.Saved[wire.LibraryView], error) {
	if err := sortable(v, wire.LibraryTable, view.Sort); err != nil {
		return wire.Saved[wire.LibraryView]{}, err
	}
	return a.db.SaveLibraryView(r.Context(), v.space.Id, view)
}

func (a *Server) saveHostingView(r *http.Request, v visit, view wire.HostingView) (wire.Saved[wire.HostingView], error) {
	if err := sortable(v, wire.HostingTable, view.Sort); err != nil {
		return wire.Saved[wire.HostingView]{}, err
	}
	return a.db.SaveHostingView(r.Context(), v.space.Id, view)
}

func (a *Server) login(w http.ResponseWriter, r *http.Request, v visit) error {
	input, err := decode[wire.LoginRequest](w, r)
	if err == nil {
		err = input.Validate()
	}
	if err != nil {
		if a.cfg.Public {
			SetSessionCookieForPrefix(w, a.cfg.UrlPrefix, v.token, time.Now(), session.Lifetime, true)
		}
		return err
	}
	signedIn, err := v.space.Login(r.Context(), input)
	if a.cfg.Public {
		persistent := input.Remember
		if err == nil {
			persistent = !v.space.Actor().Ephemeral
		}
		SetSessionCookieForPrefix(w, a.cfg.UrlPrefix, v.token, time.Now(), session.Lifetime, persistent)
	}
	switch {
	case err != nil:
		return err
	case signedIn == nil:
		writeJson(w, http.StatusOK, wire.ServiceLogin{Service: true})
	default:
		writeJson(w, http.StatusOK, signedIn)
	}
	return nil
}

func (a *Server) logout(w http.ResponseWriter, r *http.Request, v visit) error {
	ended, err := v.space.Logout(r.Context())
	if ended {
		ClearSessionCookieForPrefix(w, a.cfg.UrlPrefix)
	}
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (a *Server) profile(r *http.Request, v visit) (wire.ProfileSummary, error) {
	return v.space.Profile(r.Context())
}

func (a *Server) devices(r *http.Request, v visit) (wire.DeviceList, error) {
	return v.space.ListDevices(r.Context())
}

func (a *Server) createDevice(r *http.Request, v visit) (wire.DeviceSummary, error) {
	return v.space.CreateDevice(r.Context())
}

func (a *Server) importDevices(r *http.Request, v visit, input wire.DeviceImportRequest) (wire.DeviceImportResult, error) {
	return v.space.ImportDevices(r.Context(), input)
}

func (a *Server) updateDevice(r *http.Request, v visit, input wire.DeviceSettings) (wire.DeviceSummary, error) {
	id := r.PathValue("id")
	if !wire.Uuid(id) {
		return wire.DeviceSummary{}, fault.NotFound
	}
	return v.space.UpdateDevice(r.Context(), id, input)
}

func (a *Server) renameDevice(r *http.Request, v visit, input wire.RenameDeviceRequest) (wire.DeviceSummary, error) {
	id := r.PathValue("id")
	if !wire.Uuid(id) {
		return wire.DeviceSummary{}, fault.NotFound
	}
	return v.space.RenameDevice(r.Context(), id, input)
}

func (a *Server) activateDevice(r *http.Request, v visit) (wire.DeviceSummary, error) {
	id := r.PathValue("id")
	if !wire.Uuid(id) {
		return wire.DeviceSummary{}, fault.NotFound
	}
	return v.space.ActivateDevice(r.Context(), id)
}

func (a *Server) exportDevices(r *http.Request, v visit, input wire.DeviceIdsRequest) (wire.DeviceExport, error) {
	return v.space.ExportDevices(r.Context(), input.Ids)
}

func (a *Server) deleteDevices(r *http.Request, v visit, input wire.DeviceIdsRequest) (none, error) {
	return none{}, v.space.DeleteDevices(r.Context(), input.Ids)
}
