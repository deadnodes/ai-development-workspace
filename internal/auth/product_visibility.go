package auth

import (
	"context"
	"slices"
)

// PrivateProductViewer derives the membership identity independently of grants.
func PrivateProductViewer(ctx context.Context) (user string, restricted bool) {
	ids, restricted := PrivateProductViewerIDs(ctx)
	if len(ids) > 0 {
		return ids[0], restricted
	}
	return "", restricted
}

func PrivateProductViewerIDs(ctx context.Context) (ids []string, restricted bool) {
	if p, ok := FromContext(ctx); ok && IsEmergencySession(p) {
		return nil, true
	}
	principal, ok := FromContext(ctx)
	if !ok {
		return nil, false
	}
	switch principal.Kind {
	case "service", "worker":
		return nil, false
	case "human":
		return append([]string{principal.ID}, principal.FormerIDs...), true
	case "agent":
		if principal.Service {
			return []string{principal.ID}, true
		}
		return append([]string{principal.Owner}, principal.FormerIDs...), true
	default:
		return []string{}, true
	}
}

func PersonIDMatches(ctx context.Context, storedID string) bool {
	principal, ok := FromContext(ctx)
	if !ok {
		return false
	}
	if IsEmergencySession(principal) {
		return false
	}
	switch principal.Kind {
	case "human":
		return storedID == principal.ID || slices.Contains(principal.FormerIDs, storedID)
	case "agent":
		return storedID == principal.Owner || slices.Contains(principal.FormerIDs, storedID)
	default:
		return false
	}
}

// RequiresExistingProduct preserves the separate boundary for retained rows.
func RequiresExistingProduct(ctx context.Context) bool {
	principal, ok := FromContext(ctx)
	return ok && !(principal.Kind == "service" && principal.ID == "service/bootstrap")
}

func InstanceAdmin(ctx context.Context) bool {
	principal, ok := FromContext(ctx)
	return ok && (principal.Kind == "human" || (principal.Kind == "service" && principal.ID == "service/bootstrap")) && principal.Role == "admin" && slices.Contains(principal.Permissions, "admin") && slices.Contains(principal.Products, "*")
}

func ProductVisible(ctx context.Context, visibility, owner string, members []string) bool {
	ids, restricted := PrivateProductViewerIDs(ctx)
	if visibility != "private" || !restricted {
		return true
	}
	for _, id := range ids {
		if id != "" && (id == owner || slices.Contains(members, id)) {
			return true
		}
	}
	return false
}
