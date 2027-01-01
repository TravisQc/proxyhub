package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const delegatedResourceAccessEvent = "admin_delegated_resource_access"

type delegatedResourceAttempt struct {
	ActorUserID           int64  `json:"actor_user_id"`
	EffectiveUserID       int64  `json:"effective_user_id"`
	Method                string `json:"method"`
	AttemptedRoutePattern string `json:"attempted_route_pattern"`
	ResourceID            int64  `json:"resource_id,omitempty"`
}

// auditDelegatedResourceAccess records authenticated delegated access attempts.
// It must run after password/MFA gates. Recording before dispatch preserves the
// original ResponseWriter, including streaming and connection-deadline support.
func (s *Server) auditDelegatedResourceAccess(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := UserScopeFromContext(r.Context())
		if ok && scope.IsSuperAdmin() && scope.UserID > 0 && EffectiveUserID(scope) != scope.UserID && delegatedResourcePattern(r.Pattern) {
			attempt := delegatedResourceAttempt{ActorUserID: scope.UserID, EffectiveUserID: EffectiveUserID(scope), Method: r.Method, AttemptedRoutePattern: r.Pattern}
			if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err == nil && id > 0 {
				attempt.ResourceID = id
			}
			detail, err := json.Marshal(attempt)
			if err != nil {
				s.logger.Warn("encode delegated resource audit failed", "error", err)
			} else {
				s.recordAudit(delegatedResourceAccessEvent, s.clientIP(r), strconv.FormatInt(scope.UserID, 10), string(detail), "")
			}
		}
		next(w, r)
	}
}

func delegatedResourcePattern(pattern string) bool {
	_, route, hasMethod := strings.Cut(pattern, " ")
	if !hasMethod {
		route = pattern
	}
	for _, prefix := range []string{"/api/airports", "/api/endpoints"} {
		if route == prefix || strings.HasPrefix(route, prefix+"/") {
			return true
		}
	}
	return false
}

// delegatedViewAuditDetail gives switch/exit events stable numeric attribution.
func delegatedViewAuditDetail(actorID, effectiveUserID int64) string {
	return `{"actor_user_id":` + strconv.FormatInt(actorID, 10) + `,"effective_user_id":` + strconv.FormatInt(effectiveUserID, 10) + `}`
}
