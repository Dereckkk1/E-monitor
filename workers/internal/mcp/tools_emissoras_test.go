package mcp

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/api/handlers"
	"radiocheck/internal/catalog"
	"radiocheck/internal/mcp/mcptest"
)

func TestBuscarEmissoras_ParidadeComATela(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	admin := mcptest.Usuario(t, ctx, pool, "admin", true)
	for _, n := range []string{"Rádio Alfa", "Rádio Beta", "Alfa News", "Gama FM"} {
		mcptest.Emissora(t, ctx, pool, n, 1000)
	}
	h := &handlers.StationsHandler{Repo: catalog.NewStations(pool)}
	var tela catalog.ListOutput
	require.NoError(t, json.Unmarshal(chamarHandler(t, h.List, "/stations?q=alfa&page=1&limit=25", nil, admin), &tela))

	out := chamarTool(t, cfgTeste(pool), "buscar_emissoras", map[string]any{"busca": "alfa"})
	var idsTela []string
	for _, s := range tela.Data {
		idsTela = append(idsTela, s.ID.String())
	}
	require.Equal(t, idsTela, ids(t, itens(t, out), "id"))
	require.EqualValues(t, tela.Total, pag(t, out)["total"])

	texto, _ := chamarNoServidor(t, novoServidor(cfgTeste(pool), principalTeste), "buscar_emissoras", map[string]any{})
	require.NotContains(t, texto, "teste.mcp/", "stream_url nunca sai")
}

func TestBuscarEmissoras_ContratadaPor(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	cli := mcptest.Cliente(t, ctx, pool, "Cliente")
	dentro := mcptest.Emissora(t, ctx, pool, "Contratada", 0)
	mcptest.Emissora(t, ctx, pool, "Fora", 0)
	camp := mcptest.Campanha(t, ctx, pool, cli, "Camp", "2026-10-01", "2026-10-31", dentro)
	mcptest.EstadoCampanha(t, ctx, pool, camp, "ativa")

	out := chamarTool(t, cfgTeste(pool), "buscar_emissoras", map[string]any{"contratada_por": cli.String()})
	require.Equal(t, []string{dentro.String()}, ids(t, itens(t, out), "id"))
	require.Equal(t, true, itens(t, out)[0]["contrato"].(map[string]any)["no_ar"])

	// programada no futuro: não está no ar e "comeca_em" é a DATA de calendário
	// (um instante UTC viraria o dia anterior em America/Sao_Paulo).
	futura := mcptest.Emissora(t, ctx, pool, "Futura", 0)
	prog := mcptest.Campanha(t, ctx, pool, cli, "Camp futura", "2030-03-15", "2030-04-15", futura)
	mcptest.EstadoCampanha(t, ctx, pool, prog, "programada")
	out = chamarTool(t, cfgTeste(pool), "buscar_emissoras", map[string]any{"contratada_por": cli.String(), "busca": "futura"})
	ct := itens(t, out)[0]["contrato"].(map[string]any)
	require.Equal(t, false, ct["no_ar"])
	require.Equal(t, "2030-03-15", ct["comeca_em"])
}

func TestObterEmissora_AnatelCidadesECampanhas(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	admin := mcptest.Usuario(t, ctx, pool, "admin", true)
	cli := mcptest.Cliente(t, ctx, pool, "Cliente")
	est := mcptest.Emissora(t, ctx, pool, "Rádio Goiás", 1500)
	_, err := pool.Exec(ctx, `
		UPDATE stations SET anatel_class = 'A4', anatel_coverage_km = 24, anatel_reach_km = 36, anatel_match_tier = 'exact'
		WHERE id = $1`, est)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO station_coverage_cities (station_id, ibge_code, city, state, distance_km, is_home, latitude, longitude)
		VALUES ($1, 5208707, 'Goiânia', 'GO', 0, true, -16.68, -49.25)`, est)
	require.NoError(t, err)
	camp := mcptest.Campanha(t, ctx, pool, cli, "Camp", "2026-10-01", "2026-10-31", est)
	mcptest.EstadoCampanha(t, ctx, pool, camp, "ativa")

	h := &handlers.StationsHandler{Repo: catalog.NewStations(pool)}
	var tela catalog.Station
	require.NoError(t, json.Unmarshal(chamarHandler(t, h.Get, "/x", map[string]string{"id": est.String()}, admin), &tela))

	out := chamarTool(t, cfgTeste(pool), "obter_emissora", map[string]any{"emissora_id": est.String()})
	e := out["emissora"].(map[string]any)
	require.Equal(t, tela.Name, e["nome"])
	require.EqualValues(t, *tela.PMM, e["pmm"])
	a := out["anatel"].(map[string]any)
	require.Equal(t, "A4", a["classe"])
	require.EqualValues(t, 36, a["alcance_km"])
	cid := out["cidades_no_alcance"].(map[string]any)
	require.EqualValues(t, 1, cid["total"])
	require.Equal(t, "Goiânia", cid["itens"].([]any)[0].(map[string]any)["cidade"])
	require.Equal(t, camp.String(), out["campanhas"].([]any)[0].(map[string]any)["campanha"].(map[string]any)["id"])
	require.NotEmpty(t, out["ressalvas"])

	require.Contains(t, chamarToolErro(t, cfgTeste(pool), "obter_emissora",
		map[string]any{"emissora_id": uuid.NewString()}), "[nao_encontrado]")
}

func TestBuscarEmissoras_EntradaNormalizada(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	mcptest.Emissora(t, ctx, pool, "Rádio Normalizada", 0)
	out := chamarTool(t, cfgTeste(pool), "buscar_emissoras", map[string]any{"banda": " fm ", "busca": "normalizada"})
	require.EqualValues(t, 1, pag(t, out)["total"], "banda em minúsculas e com espaço é normalizada")
	require.Contains(t, chamarToolErro(t, cfgTeste(pool), "buscar_emissoras",
		map[string]any{"contratada_por": uuid.NewString()}), "[nao_encontrado]")
}

func TestObterEmissora_PerfilEmPortugues(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	est := mcptest.Emissora(t, ctx, pool, "Rádio Perfil", 0)
	_, err := pool.Exec(ctx, `UPDATE stations SET metadata = $2::jsonb WHERE id = $1`, est, `{
		"categories": ["Sertanejo"],
		"vendor_site": "https://vendor.example/radio",
		"audience_profile": {
			"gender": {"male": 40.5, "female": 59.5},
			"socialClass": {"classeAB": 20, "classeC": 50, "classeDE": 30},
			"ageRanges": {"range18to24": 15, "range25to49": 55, "range50plus": 30}
		}}`)
	require.NoError(t, err)

	out := chamarTool(t, cfgTeste(pool), "obter_emissora", map[string]any{"emissora_id": est.String()})
	p := out["perfil"].(map[string]any)
	require.Equal(t, "https://vendor.example/radio", p["site"], "sem website, cai no vendor_site")
	a := p["perfil_audiencia"].(map[string]any)
	require.EqualValues(t, 40.5, a["genero"].(map[string]any)["masculino"])
	require.EqualValues(t, 59.5, a["genero"].(map[string]any)["feminino"])
	require.EqualValues(t, 55, a["faixas_etarias"].(map[string]any)["de_25_a_49"])
	require.EqualValues(t, 50, a["classe_social"].(map[string]any)["c"])

	_, err = pool.Exec(ctx, `UPDATE stations SET metadata = metadata || '{"website":"https://site.example"}'::jsonb WHERE id = $1`, est)
	require.NoError(t, err)
	out = chamarTool(t, cfgTeste(pool), "obter_emissora", map[string]any{"emissora_id": est.String()})
	require.Equal(t, "https://site.example", out["perfil"].(map[string]any)["site"], "website tem precedência")

	// só parte do perfil: o resto é null, não zero
	_, err = pool.Exec(ctx, `UPDATE stations SET metadata = '{"audience_profile":{"gender":{"male":10,"female":90}}}'::jsonb WHERE id = $1`, est)
	require.NoError(t, err)
	out = chamarTool(t, cfgTeste(pool), "obter_emissora", map[string]any{"emissora_id": est.String()})
	a = out["perfil"].(map[string]any)["perfil_audiencia"].(map[string]any)
	require.Nil(t, a["faixas_etarias"])
	require.Nil(t, a["classe_social"])
}

func TestObterEmissora_ContatosDeCobranca(t *testing.T) {
	ctx, pool := mcptest.DBCatalogo(t)
	est := mcptest.Emissora(t, ctx, pool, "Rádio Cobrança", 0)

	out := chamarTool(t, cfgTeste(pool), "obter_emissora", map[string]any{"emissora_id": est.String()})
	cc := out["contatos_cobranca"].(map[string]any)
	require.Equal(t, []any{}, cc["para"])
	require.Equal(t, []any{}, cc["cc"])
	require.Equal(t, []any{}, cc["telefones"])
	require.Nil(t, cc["origem"])
	require.Contains(t, out["ressalvas"], "Sem e-mail no Para: a emissora não recebe a cobrança semanal do hub.")

	_, err := pool.Exec(ctx, `INSERT INTO station_billing_contacts (station_id, emails_to, emails_cc, phones, source)
		VALUES ($1, '{opec@radio.test}', '{gerente@radio.test}', '{"(11) 5555-0101"}', 'planilha')`, est)
	require.NoError(t, err)
	out = chamarTool(t, cfgTeste(pool), "obter_emissora", map[string]any{"emissora_id": est.String()})
	cc = out["contatos_cobranca"].(map[string]any)
	require.Equal(t, []any{"opec@radio.test"}, cc["para"])
	require.Equal(t, []any{"gerente@radio.test"}, cc["cc"])
	require.Equal(t, []any{"(11) 5555-0101"}, cc["telefones"])
	require.Equal(t, "planilha", cc["origem"])
	require.NotNil(t, cc["atualizado_em"])
	require.NotContains(t, out["ressalvas"], "Sem e-mail no Para: a emissora não recebe a cobrança semanal do hub.")
}

// A descrição do obter_emissora diz que os contatos de cobrança vêm nele e que o
// email_comercial do perfil não é o da cobrança: é o que faz o modelo não
// confundir os dois.
func TestObterEmissora_DescricaoCitaOsContatosDeCobranca(t *testing.T) {
	_, pool := mcptest.DBCatalogo(t)
	d := descricaoDaTool(t, cfgTeste(pool), "obter_emissora")
	require.Contains(t, d, "contatos de cobrança (para, cc, telefones)")
	require.Contains(t, d, "email_comercial do perfil NÃO é o da cobrança")
}
