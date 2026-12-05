package api

import (
	"net/http"
	"os"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

func (a *Server) storeSources(_ *http.Request, _ visit) (wire.StoreListResult, error) {
	if a.store == nil {
		return wire.StoreListResult{}, fault.NotFound
	}
	return a.store.Stores(), nil
}

func (a *Server) storeCatalog(r *http.Request, v visit) (wire.StoreCatalogPage, error) {
	if a.store == nil {
		return wire.StoreCatalogPage{}, fault.NotFound
	}
	storeId := r.URL.Query().Get("store")
	if storeId != "" && !wire.ValidStoreId(storeId) {
		return wire.StoreCatalogPage{}, fault.InvalidRequest
	}
	query, err := listQuery(r.URL.Query(), wire.StoreTable)
	if err != nil {
		return wire.StoreCatalogPage{}, err
	}
	return a.store.Catalog(r.Context(), v.actor.Scope(), storeId, query)
}

func (a *Server) storeSelection(r *http.Request, _ visit, input wire.Selection) (wire.SelectionResult, error) {
	if a.store == nil {
		return wire.SelectionResult{}, fault.NotFound
	}
	if err := input.For(wire.StoreTable); err != nil {
		return wire.SelectionResult{}, err
	}
	storeId := r.URL.Query().Get("store")
	if storeId != "" && !wire.ValidStoreId(storeId) {
		return wire.SelectionResult{}, fault.InvalidRequest
	}
	ids, err := a.store.Select(r.Context(), storeId, input)
	return wire.SelectionResult{Ids: ids}, err
}

func (a *Server) storeRefresh(r *http.Request, _ visit, input wire.StoreRefreshRequest) (wire.StoreSourceInfo, error) {
	if a.store == nil {
		return wire.StoreSourceInfo{}, fault.NotFound
	}
	return a.store.Refresh(r.Context(), input.StoreId)
}

func (a *Server) storeVersions(r *http.Request, v visit, input wire.StoreVersionsRequest) (wire.StoreVersionsResult, error) {
	if a.store == nil {
		return wire.StoreVersionsResult{}, fault.NotFound
	}
	return a.store.Versions(r.Context(), v.actor.Scope(), input)
}

func (a *Server) storeDownloads(r *http.Request, v visit, input wire.StoreDownloadRequest) (none, error) {
	if a.store == nil {
		return none{}, fault.NotFound
	}
	return none{}, a.store.QueueDownloads(r.Context(), v.actor.Scope(), v.space.Id, input)
}

func (a *Server) storeIcon(w http.ResponseWriter, r *http.Request, _ visit) error {
	if a.store == nil {
		return fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return err
	}
	path, err := a.store.IconFile(owner+"/"+repo, r.PathValue("name"))
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return fault.NotFound
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age="+yearSeconds+", immutable")
	http.ServeContent(w, r, r.PathValue("name"), stat.ModTime(), file)
	return nil
}
