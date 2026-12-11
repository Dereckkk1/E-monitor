package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"radiocheck/internal/mcp/mcptest"
	"radiocheck/internal/postsale"
)

// Espelho de pós-venda no MCP (spec do hub 2026-12-10, §6): listar_pos_vendas
// junta os enviados no hub, com origem e link, e sem tela neste portal.
func TestListarPosVendas_TrazOEspelhoDoHubComOrigemELink(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	cli := mcptest.Cliente(t, ctx, pool, "Cliente Espelho")
	est := mcptest.Emissora(t, ctx, pool, "Rádio X", 1000)
	camp := mcptest.Campanha(t, ctx, pool, cli, "Camp", "2026-09-01", "2026-09-30", est)
	proprio := mcptest.PosVenda(t, ctx, pool, cli, camp, "Fechamento próprio", "2026-09-01", "2026-09-30", true,
		&postsale.Payload{Version: postsale.PayloadVersion, Title: "Fechamento próprio"},
		postsale.RecipientInput{Email: "a@cliente.com", Name: "Ana"})

	repo := postsale.NewRepo(pool)
	gravou, err := repo.GravarEspelho(ctx, postsale.OrigemHub, postsale.Ficha{
		ID: "hub-mcp-1", ClienteID: "hc-1", Titulo: "Pós-venda do hub",
		Meios:     []string{"radio", "ooh"},
		Campanhas: []postsale.FichaCampanha{{ID: "hc", Nome: "Camp do hub"}},
		Periodo:   &postsale.FichaPeriodo{De: "2026-09-01", Ate: "2026-09-30"},
		CriadoEm:  "2030-01-01T10:00:00.000Z", EnviadoEm: "2030-01-01T10:00:00.000Z",
		Aberturas: postsale.FichaAberturas{Abriram: 3, Total: 7},
		Link:      "https://clientes.emidiastec.com.br/cs/pos-venda/hub-mcp-1", AtualizadoEm: "2030-01-01T10:00:00.000Z",
	}, cli)
	require.NoError(t, err)
	require.True(t, gravou)

	cfg := cfgTeste(pool)
	l := chamarTool(t, cfg, "listar_pos_vendas", map[string]any{"cliente_id": cli.String()})
	require.EqualValues(t, 2, pag(t, l)["total"])
	require.EqualValues(t, 2, l["contagens"].(map[string]any)["enviados"], "as contagens somam o espelho")

	var esp, prop map[string]any
	for _, it := range itens(t, l) {
		switch it["origem"] {
		case "hub":
			esp = it
		case "emonitor":
			prop = it
		}
	}
	require.NotNil(t, esp)
	require.NotNil(t, prop)

	require.Equal(t, "Pós-venda do hub", esp["titulo"])
	require.Equal(t, "enviado", esp["estado"])
	require.Equal(t, []any{"radio", "ooh"}, esp["meios"])
	require.Equal(t, "https://clientes.emidiastec.com.br/cs/pos-venda/hub-mcp-1", esp["link"])
	require.Nil(t, esp["tela"], "o id do espelho não existe em /admin/pos-venda/:id")
	require.EqualValues(t, 7, esp["destinatarios"])
	require.EqualValues(t, 3, esp["abriram"], "a mesma conta 'abriram X de Y' da lista")

	require.Equal(t, proprio.String(), prop["id"])
	require.Equal(t, "https://portal.teste/admin/pos-venda/"+proprio.String(), prop["tela"])
	require.Nil(t, prop["link"])
	require.Equal(t, []any{"radio"}, prop["meios"])

	// A descrição da tool deixa de dizer que o espelho não existe e diz o que ele é.
	var desc string
	for _, tl := range listarToolsDoServidor(t) {
		if tl.Name == "listar_pos_vendas" {
			desc = tl.Description
		}
	}
	require.Contains(t, desc, "hub")
	require.Contains(t, desc, "link")
}
