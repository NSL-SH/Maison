package server

import (
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/apps"
)

// markDashboard flags Maison's own container, and every container of its compose
// project, in an untracked list. self is this process's container id ("" outside
// a container, where nothing is flagged).
func markDashboard(list []apps.Untracked, self string) {
	if self == "" {
		return
	}
	project, found := "", false
	for i := range list {
		if strings.HasPrefix(self, list[i].ID) {
			list[i].Dashboard, project, found = true, list[i].Project, true
		}
	}
	if !found || project == "" {
		return
	}
	for i := range list {
		if list[i].Project == project {
			list[i].Dashboard = true
		}
	}
}

// handleUntrackedAction stops or removes one untracked container (Settings ›
// Resources › Apps): POST /api/system/containers/untracked/{id}/{stop|remove}.
//
// Only a container that is untracked at the moment of the request is acted on —
// the id is looked up in a list built now, not trusted from the page — so an app
// installed since the page loaded cannot be reached through here. Maison's own
// container, and every container of its compose project, are refused: stopping
// them would take the dashboard down mid-request.
//
// Remove takes the container's anonymous volumes with it, as the orphan cleanup
// does. Data bind-mounted from the host is not a volume and stays.
func (s *Server) handleUntrackedAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireApps(w) {
		return
	}
	if s.dx == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "docker unavailable"})
		return
	}
	id, action := chi.URLParam(r, "id"), chi.URLParam(r, "action")
	if action != "stop" && action != "remove" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown action"})
		return
	}
	if len(id) < 12 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "container id too short"})
		return
	}
	ctx := r.Context()
	list, err := s.apps.Untracked(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	markDashboard(list, selfContainerID())
	var target *apps.Untracked
	for i := range list {
		if strings.HasPrefix(id, list[i].ID) {
			target = &list[i]
			break
		}
	}
	if target == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "this container belongs to an app now, or is gone"})
		return
	}
	if target.Dashboard {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this container runs the dashboard itself"})
		return
	}

	if action == "stop" {
		err = s.dx.StopContainer(ctx, target.ID)
	} else {
		err = s.dx.RemoveContainer(ctx, target.ID)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("untracked container %s (%s): %s", target.Name, target.ID, action)
	s.apps.InvalidateContainers()
	s.storage.invalidateDocker()
	s.broadcastApps()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
