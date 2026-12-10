package handlers

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// O contrato de 2026-12-10 para a reconciliação do hub: `role`, `client_ids`
// (ids do E-monitor), `updated_at` e `hub_id`, além do que já existia.

type linhaUsuarioNova struct {
	ExternalID string   `json:"externalId"`
	HubUserID  *string  `json:"hubUserId"`
	HubID      *string  `json:"hub_id"`
	Role       string   `json:"role"`
	ClientIDs  []string `json:"client_ids"`
	UpdatedAt  string   `json:"updated_at"`
}

type paginaUsuariosNova struct {
	Users      []linhaUsuarioNova `json:"users"`
	NextCursor *string            `json:"nextCursor"`
}

func TestHubUsers_DevolveRoleCarteiraRelogioEHubId(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, nil)
	c2 := criaClienteCom(t, ctx, pool, "C2", nil, nil)
	hid := "hu-v"
	viewer, _ := criaViewer(t, ctx, pool, &hid, c1, c2)
	admin := criaUsuario(t, ctx, pool, nil)
	setUpdatedAt(t, ctx, pool, viewer, "2026-12-10T12:34:56.789Z")
	h := NewHubSyncHandler(pool, hubConfigurado())

	rec, req := pedidoUsuarios("", chaveDeTeste)
	h.ListUsers(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var r paginaUsuariosNova
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
	porID := map[string]linhaUsuarioNova{}
	for _, u := range r.Users {
		porID[u.ExternalID] = u
	}

	v := porID[viewer.String()]
	require.Equal(t, "viewer", v.Role)
	require.ElementsMatch(t, []string{c1, c2}, v.ClientIDs, "ids do E-MONITOR, não do hub")
	require.Equal(t, "2026-12-10T12:34:56.789Z", v.UpdatedAt)
	require.NotNil(t, v.HubID)
	require.Equal(t, "hu-v", *v.HubID)
	require.Equal(t, "hu-v", *v.HubUserID, "o campo antigo continua")

	a := porID[admin.String()]
	require.Equal(t, "admin", a.Role)
	require.NotNil(t, a.ClientIDs, "admin devolve [] e não null")
	require.Empty(t, a.ClientIDs)
	require.Nil(t, a.HubID)
	require.NotEmpty(t, a.UpdatedAt)

	// A linha crua tem as chaves do contrato.
	var cru struct {
		Users []map[string]json.RawMessage `json:"users"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &cru))
	for _, chave := range []string{"role", "client_ids", "updated_at", "hub_id", "externalId", "email", "name", "active", "hubUserId"} {
		require.Contains(t, cru.Users[0], chave)
	}
}

func TestHubUsers_ContinuaPaginandoPorCursorComOsCamposNovos(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, nil)
	for i := 0; i < 3; i++ {
		criaViewer(t, ctx, pool, nil, c1)
	}
	h := NewHubSyncHandler(pool, hubConfigurado())

	rec, req := pedidoUsuarios("?limit=2", chaveDeTeste)
	h.ListUsers(rec, req)
	var p1 paginaUsuariosNova
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p1))
	require.Len(t, p1.Users, 2)
	require.NotNil(t, p1.NextCursor)

	rec, req = pedidoUsuarios("?limit=2&cursor="+*p1.NextCursor, chaveDeTeste)
	h.ListUsers(rec, req)
	var p2 paginaUsuariosNova
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p2))
	require.Len(t, p2.Users, 1)
	require.Nil(t, p2.NextCursor)
	require.Equal(t, []string{c1}, p2.Users[0].ClientIDs)
}
