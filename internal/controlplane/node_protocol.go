package controlplane

import (
	"net/http"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

// requireNodeProtocol performs exact negotiation for the internal pre-release
// API. Mixed versions fail before handlers can read bodies or mutate state.
func requireNodeProtocol(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		requested := r.Header.Values(nodev1.VersionHeader)
		if len(requested) != 1 || requested[0] != nodev1.Version {
			w.Header().Set("Upgrade", "Ampule-Node/"+nodev1.Version)
			writeProblem(w, http.StatusUpgradeRequired, "Unsupported node protocol version",
				"this control plane requires node protocol version "+nodev1.Version)
			return
		}
		next(w, r)
	}
}
