package server

import (
	"github.com/taliove/proxyhub/internal/store"
	"testing"
)

func seedQuotaUser(t *testing.T, st *store.Store, username string, maxAirports, maxEndpoints int) int64 {
	t.Helper()
	u, err := st.CreateUser(username, "x", store.RoleUser, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUserQuota(&store.UserQuota{UserID: u.ID, MaxAirports: maxAirports, MaxEndpoints: maxEndpoints}); err != nil {
		t.Fatal(err)
	}
	return u.ID
}
func seedSuperAdmin(t *testing.T, st *store.Store) int64 {
	t.Helper()
	u, err := st.CreateUser("boss", "x", store.RoleSuperAdmin, false)
	if err != nil {
		t.Fatalf("CreateUser(super) error = %v", err)
	}
	return u.ID
}
