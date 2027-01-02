package transport

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"releasecontrol/internal/domain"
	"strings"
)

type uiStateService interface {
	UIState(context.Context, string, string) (domain.UIState, error)
}

func uiStateSnapshot(service Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, ok := service.(uiStateService)
		if !ok {
			write(w, 501, map[string]string{"error": "bounded browser reader unavailable"})
			return
		}
		for k, v := range r.URL.Query() {
			if (k != "product_id" && k != "feature_id") || len(v) != 1 {
				write(w, 400, map[string]string{"error": "invalid UI scope"})
				return
			}
		}
		v, e := reader.UIState(r.Context(), r.URL.Query().Get("product_id"), r.URL.Query().Get("feature_id"))
		if e != nil {
			respond(w, nil, e)
			return
		}
		b, e := marshalUIState(v)
		if e != nil {
			respond(w, nil, e)
			return
		}
		h := sha256.Sum256(b)
		tag := `"` + hex.EncodeToString(h[:]) + `"`
		w.Header().Set("ETag", tag)
		w.Header().Set("Vary", "Cookie, Authorization, Accept-Encoding")
		for _, candidate := range strings.Split(r.Header.Get("If-None-Match"), ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == tag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		// A large Product takes over a megabyte, seconds on a slow link.
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			z := gzip.NewWriter(w)
			_, _ = z.Write(b)
			_ = z.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	}
}

func marshalUIState(v domain.UIState) ([]byte, error) {
	integrations := make([]any, 0, len(v.Integrations))
	for _, integration := range v.Integrations {
		if v.Projection.FeatureID != "" && integration.FeatureID == v.Projection.FeatureID {
			integrations = append(integrations, integration)
			continue
		}
		integrations = append(integrations, struct {
			ID           string               `json:"id"`
			ProductID    string               `json:"product_id"`
			FeatureID    string               `json:"feature_id"`
			Title        string               `json:"title"`
			Status       string               `json:"status"`
			Position     int                  `json:"position"`
			Kind         string               `json:"kind"`
			Branches     []domain.Branch      `json:"branches,omitempty"`
			PullRequests []domain.PullRequest `json:"pull_requests,omitempty"`
			Commits      []domain.Commit      `json:"commits,omitempty"`
			Repositories []string             `json:"repositories,omitempty"`
		}{integration.ID, integration.ProductID, integration.FeatureID, integration.Title, integration.Status, integration.Position, integration.Kind, integration.Branches, integration.PullRequests, integration.Commits, integration.Repositories})
	}
	return json.Marshal(struct {
		domain.State
		Integrations []any               `json:"integrations"`
		Projection   domain.UIProjection `json:"projection"`
	}{State: v.State, Integrations: integrations, Projection: v.Projection})
}

func acceptsGzip(header string) bool {
	for _, item := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(item), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			q := strings.ReplaceAll(params, " ", "")
			return q != "q=0" && !strings.HasPrefix(q, "q=0.0")
		}
	}
	return false
}
