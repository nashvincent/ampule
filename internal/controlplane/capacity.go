package controlplane

import "net/http"

func (s *Server) capacityDemand(w http.ResponseWriter, r *http.Request) {
	snapshot, err := s.store.CapacitySnapshot(r.Context())
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "Capacity state is unavailable", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}
