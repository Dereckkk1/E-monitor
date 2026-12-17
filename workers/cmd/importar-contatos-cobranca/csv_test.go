package main

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/catalog"
)

func TestLeCSV_JuntaIgnoraENormaliza(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	conteudo := "\xef\xbb\xbf" + `linhas_planilha,nome_planilha,Situacao,EMISSORA_ID,emails,telefones,extra
"5;214",Rádio A,casou,` + a.String() + `,"fulano@radio-a.test; OPEC@radio-a.test ;ciclano@radio-a.test","(11) 5555-0101",
353,Rádio A,escolher,` + a.String() + `,"opec@radio-a.test, nova@radio-a.test","(11) 5555-0101;11 5555-0102",
40,Rádio B,nao_achou,,"beltrano@radio-b.test",,
41,Rádio C,ignorar,` + b.String() + `,"outro@radio-c.test",,
`
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Empty(t, l.Problemas)
	require.Equal(t, []uuid.UUID{a}, l.Ordem)
	require.Equal(t, catalog.BillingContacts{
		To:     []string{"fulano@radio-a.test", "opec@radio-a.test", "ciclano@radio-a.test", "nova@radio-a.test"},
		Cc:     []string{},
		Phones: []string{"(11) 5555-0101", "11 5555-0102"},
	}, l.PorEmissora[a])
	require.Equal(t, []int{2, 3}, l.Linhas[a])
	require.Len(t, l.Ignoradas, 2)
	require.Equal(t, 4, l.Ignoradas[0].Linha)
	require.Contains(t, l.Ignoradas[0].Motivo, "sem emissora_id")
	require.Contains(t, l.Ignoradas[1].Motivo, "ignorar")
}

func TestLeCSV_PontoEVirgulaDoExcel(t *testing.T) {
	a := uuid.New()
	conteudo := "emissora_id;emails;telefones;situacao\n" + a.String() + ";\"opec@radio-a.test;vendas@radio-a.test\";(11) 5555-0101;casou\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Empty(t, l.Problemas)
	require.Equal(t, []string{"opec@radio-a.test", "vendas@radio-a.test"}, l.PorEmissora[a].To)
}

func TestLeCSV_FaltaColuna(t *testing.T) {
	_, err := leCSV([]byte("emissora_id,emails,situacao\n"))
	require.ErrorContains(t, err, `falta a coluna "telefones"`)
}

func TestLeCSV_ProblemasComALinhaESemValorCru(t *testing.T) {
	a := uuid.New()
	conteudo := strings.Join([]string{
		"emissora_id,emails,telefones,situacao",
		"nao-e-uuid-fulano@radio-a.test,a@radio-a.test,,casou",
		a.String() + ",vou te pedir uma gentileza,,casou",
		a.String() + ",ok@radio-a.test,ramal 22,casou",
		a.String() + ",quebrado@radio-a,,casou",
		a.String() + ",ok@radio-a.test,(11) 5555-01xx,casou",
	}, "\n") + "\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Len(t, l.Problemas, 5)
	require.Equal(t, 2, l.Problemas[0].Linha)
	require.Contains(t, l.Problemas[0].Motivo, "não é um uuid")
	require.Contains(t, l.Problemas[0].Motivo, "30 caracteres")
	require.Equal(t, 3, l.Problemas[1].Linha)
	require.Equal(t, "e-mail inválido: v***", l.Problemas[1].Motivo)
	require.Equal(t, 4, l.Problemas[2].Linha)
	require.Equal(t, "telefone inválido: ***22", l.Problemas[2].Motivo)
	require.Equal(t, "e-mail inválido: q***@radio-a", l.Problemas[3].Motivo)
	require.Equal(t, "telefone inválido: ***01", l.Problemas[4].Motivo)
	todos := ""
	for _, p := range l.Problemas {
		todos += p.Motivo + "\n"
	}
	for _, cru := range []string{"fulano", "quebrado", "gentileza", "ramal", "5555"} {
		require.NotContains(t, todos, cru)
	}
}

func TestMascaras(t *testing.T) {
	require.Equal(t, "f***@radio-a.test", mascaraEmail(" fulano@radio-a.test "))
	require.Equal(t, "x***", mascaraEmail("xyz"))
	require.Equal(t, "***", mascaraEmail(""))
	require.Equal(t, "***02", mascaraTelefone("11 5555-0102"))
	require.Equal(t, "***", mascaraTelefone("sem digitos"))
	require.Equal(t, "***7", mascaraTelefone("7"))
}

func TestLeCSV_ContatosDemaisNaoCitaValor(t *testing.T) {
	a := uuid.New()
	var emails []string
	for i := 0; i < catalog.MaxBillingEmails+1; i++ {
		emails = append(emails, "u"+strings.Repeat("x", i)+"@radio-a.test")
	}
	conteudo := "emissora_id,emails,telefones,situacao\n" + a.String() + "," + strings.Join(emails, ";") + ",,casou\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Len(t, l.Problemas, 1)
	require.Contains(t, l.Problemas[0].Motivo, "contatos demais")
	require.NotContains(t, l.Problemas[0].Motivo, "@")
}

// A planilha real tem a coluna extra "observacao" (e outras): colunas
// desconhecidas, em qualquer posição, são ignoradas.
func TestLeCSV_ColunaDesconhecidaEIgnorada(t *testing.T) {
	a := uuid.New()
	conteudo := "observacao,emissora_id,emails,telefones,situacao,candidatos\n" +
		"\"falar com o Fulano; ligar antes\"," + a.String() + ",opec@radio-a.test,,casou,\"x; y\"\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Empty(t, l.Problemas)
	require.Empty(t, l.Ignoradas)
	require.Equal(t, []string{"opec@radio-a.test"}, l.PorEmissora[a].To)
	require.Empty(t, l.PorEmissora[a].Phones)
}

// Contato que normaliza para vazio não vai para a carga: vai para as ignoradas,
// senão o ensaio diria "gravaria" e o --aplicar contaria "pulada".
func TestLeCSV_ContatoVazioVaiParaIgnoradas(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	conteudo := strings.Join([]string{
		"emissora_id,emails,telefones,situacao",
		a.String() + ", ; ,;,casou",
		b.String() + ",ok@radio-a.test,,casou",
		b.String() + ",,,casou",
	}, "\n") + "\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Empty(t, l.Problemas)
	require.Equal(t, []uuid.UUID{b}, l.Ordem)
	require.NotContains(t, l.PorEmissora, a)
	require.Len(t, l.Ignoradas, 2)
	require.Equal(t, 2, l.Ignoradas[0].Linha)
	require.Contains(t, l.Ignoradas[0].Motivo, "sem e-mail nem telefone")
	require.Equal(t, 4, l.Ignoradas[1].Linha)
	require.Equal(t, []int{3}, l.Linhas[b])
}

// situacao só aceita os quatro rótulos (sem distinguir maiúsculas): "ignorado"
// não pode virar "grava" por engano, nem o vazio.
func TestLeCSV_SituacaoValidada(t *testing.T) {
	a := uuid.New()
	conteudo := strings.Join([]string{
		"emissora_id,emails,telefones,situacao",
		a.String() + ",ok@radio-a.test,,ignorado",
		a.String() + ",ok@radio-a.test,,",
		a.String() + ",ok@radio-a.test,,IGNORAR",
		a.String() + ",ok@radio-a.test,,Casou",
		a.String() + ",ok@radio-a.test,,fulano@radio-a.test",
	}, "\n") + "\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Len(t, l.Problemas, 3)
	require.Equal(t, 2, l.Problemas[0].Linha)
	require.Contains(t, l.Problemas[0].Motivo, `"ignorado" não reconhecida`)
	require.Equal(t, 3, l.Problemas[1].Linha)
	require.Contains(t, l.Problemas[1].Motivo, "situacao vazia")
	require.Equal(t, 6, l.Problemas[2].Linha)
	require.NotContains(t, l.Problemas[2].Motivo, "fulano")
	require.Len(t, l.Ignoradas, 1)
	require.Equal(t, 4, l.Ignoradas[0].Linha)
	require.Equal(t, []int{5}, l.Linhas[a])
}

func TestLeCSV_BOMComEmissoraIDNaPrimeiraColuna(t *testing.T) {
	a := uuid.New()
	conteudo := "\xef\xbb\xbfemissora_id,emails,telefones,situacao\n" + a.String() + ",opec@radio-a.test,,casou\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Empty(t, l.Problemas)
	require.Equal(t, []uuid.UUID{a}, l.Ordem)
}

func TestLeCSV_LinhaMalFormadaEColunasDiferentes(t *testing.T) {
	a := uuid.New()
	conteudo := strings.Join([]string{
		"emissora_id,emails,telefones,situacao",
		a.String() + `,"fulano@radio-a.test,,casou`, // aspas sem fechar (engole o resto)
	}, "\n") + "\n"
	l, err := leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.NotEmpty(t, l.Problemas)
	require.Contains(t, l.Problemas[0].Motivo, "aspas")
	require.NotContains(t, l.Problemas[0].Motivo, "fulano")
	require.Empty(t, l.Ordem)

	conteudo = strings.Join([]string{
		"emissora_id,emails,telefones,situacao",
		a.String() + ",opec@radio-a.test,casou",                     // 3 colunas
		a.String() + ",opec@radio-a.test,,casou,sobra@radio-a.test", // 5 colunas
		a.String() + ",opec@radio-a.test,,casou",
	}, "\n") + "\n"
	l, err = leCSV([]byte(conteudo))
	require.NoError(t, err)
	require.Len(t, l.Problemas, 2)
	require.Equal(t, 2, l.Problemas[0].Linha)
	require.Equal(t, 3, l.Problemas[1].Linha)
	for _, p := range l.Problemas {
		require.Contains(t, p.Motivo, "número de colunas")
		require.NotContains(t, p.Motivo, "radio-a")
	}
	require.Equal(t, []int{4}, l.Linhas[a], "a linha boa continua lida (a decisão de não gravar é do executa)")
}

func TestLeCSV_ColunaObrigatoriaRepetida(t *testing.T) {
	_, err := leCSV([]byte("emissora_id,emails,telefones,situacao,Emails\n"))
	require.ErrorContains(t, err, `a coluna "emails" aparece mais de uma vez`)
}
