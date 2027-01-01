package server

import (
	"errors"
	"github.com/taliove/proxyhub/internal/store"
	"net/http"
)

func (s *Server) currentUserID(r *http.Request) (int64, error) {
	// Ticket 07: requireAuth 注入的 context scope 是权威来源(新会话/旧会话已归一)。
	if scope, ok := UserScopeFromContext(r.Context()); ok {
		return scope.UserID, nil
	}
	// 直接调 handler 的测试可能绕过 requireAuth:回退为校验 cookie + 首个 super_admin,
	// 保持注入前的行为不变,避免直接调用逃逸鉴权边界。
	cookie, err := r.Cookie("session")
	if err != nil || !s.sessions.Validate(cookie.Value) {
		return 0, errors.New("no valid session")
	}
	return s.firstSuperAdminID()
}

// requireSuperAdmin gates admin-only handlers on the caller being a super
// admin. Until ticket 02 lands, any authenticated caller is the single
// super admin (the legacy single-admin deployment); afterwards this checks
// the session's role claim.
//
// Returns true when the caller is allowed, false after writing the error.
func (s *Server) requireSuperAdmin(w http.ResponseWriter, r *http.Request) bool {
	userID, err := s.currentUserID(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	u, err := s.st.GetUserByID(userID)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	if u.Role != store.RoleSuperAdmin {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{
			"error": "super admin required",
		})
		return false
	}
	return true
}
