package keyfactor

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// permissionSetsHandler answers GET /PermissionSets with the given JSON for page 1 and an empty list for any
// later page, as Command does once the list is exhausted.
func permissionSetsHandler(page1 string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if page := r.URL.Query().Get("PageReturned"); page == "" || page == "1" {
			_, _ = w.Write([]byte(page1))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
}

// A permission set Command returns without an Id used to panic in the debug log that prints it
// (*model.Id on a nil pointer), and again in the data source after it. It is now an error that names the set.
func TestUnitGetSecurityPermissionSetByName_MatchWithoutIDIsAnErrorNotAPanic(t *testing.T) {
	sdk := newInProcessSDKClient(permissionSetsHandler(`[{"Name":"other","Id":"1"},{"Name":"target"}]`))

	var err error
	require.NotPanics(t, func() {
		_, err = getSecurityPermissionSetByName(context.Background(), sdk, "target")
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "target")
	assert.Contains(t, err.Error(), "ID")
}

func TestUnitGetSecurityPermissionSetByName_ReturnsTheMatchWithItsID(t *testing.T) {
	sdk := newInProcessSDKClient(permissionSetsHandler(`[{"Name":"other","Id":"1"},{"Name":"target","Id":"2","Permissions":["Read"]}]`))

	got, err := getSecurityPermissionSetByName(context.Background(), sdk, "target")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.Id)
	assert.Equal(t, "2", *got.Id)
	assert.Equal(t, []string{"Read"}, got.Permissions)
}

func TestUnitGetSecurityPermissionSetByName_NoMatchIsAnError(t *testing.T) {
	sdk := newInProcessSDKClient(permissionSetsHandler(`[{"Name":"other","Id":"1"}]`))

	got, err := getSecurityPermissionSetByName(context.Background(), sdk, "target")
	require.Error(t, err)
	assert.Nil(t, got)
	assert.Contains(t, err.Error(), "target")
}
