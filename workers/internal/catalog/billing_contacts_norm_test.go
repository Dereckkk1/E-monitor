package catalog

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeBillingContacts_LimpaJuntaERecusa(t *testing.T) {
	got, err := NormalizeBillingContacts(BillingContacts{
		To:     []string{" Opec@Radio.test ", "", "opec@radio.test", "comercial@radio.test", "Joao.Silva@Radio.com.br", "a+tag@x.test"},
		Cc:     []string{"opec@radio.test", "gerente@radio.test", "GERENTE@radio.test"},
		Phones: []string{" (11)   5555-0101 ", "", "(11) 5555-0101", "55 11 5555-0102"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"opec@radio.test", "comercial@radio.test", "joao.silva@radio.com.br", "a+tag@x.test"}, got.To, "minúsculas, sem espaço, sem repetir, na ordem")
	require.Equal(t, []string{"gerente@radio.test"}, got.Cc, "quem está no Para não se repete no Cc")
	require.Equal(t, []string{"(11) 5555-0101", "55 11 5555-0102"}, got.Phones, "espaços colapsados, sem repetir")
}

func TestNormalizeBillingContacts_ListasNuncaNulas(t *testing.T) {
	got, err := NormalizeBillingContacts(BillingContacts{})
	require.NoError(t, err)
	require.NotNil(t, got.To)
	require.NotNil(t, got.Cc)
	require.NotNil(t, got.Phones)
	require.Empty(t, got.To)
}

func TestNormalizeBillingContacts_Recusas(t *testing.T) {
	casos := []struct {
		nome   string
		in     BillingContacts
		trecho string
	}{
		{"e-mail sem arroba no Para", BillingContacts{To: []string{"opec(at)radio.test"}}, `e-mail inválido em Para: "opec(at)radio.test"`},
		{"e-mail com nome no Cc", BillingContacts{Cc: []string{"Danilo <danilo@radio.test>"}}, "e-mail inválido em Cc"},
		{"frase no lugar do e-mail", BillingContacts{To: []string{"vou te pedir uma gentileza"}}, "e-mail inválido em Para"},
		{"e-mail colado", BillingContacts{To: []string{"radio fm fulano@radio-a.test"}}, "e-mail inválido em Para"},
		{"telefone com letra", BillingContacts{Phones: []string{"ramal 22"}}, `telefone inválido: "ramal 22"`},
		{"telefone curto", BillingContacts{Phones: []string{"3032-7"}}, "telefone inválido"},
		{"telefone com hífen unicode", BillingContacts{Phones: []string{"11 5555‑0103"}}, "telefone inválido"},
		{"Para acima do teto", BillingContacts{To: muitosEmails(MaxBillingEmails + 1)}, "no máximo 20 e-mails em Para"},
		{"telefones acima do teto", BillingContacts{Phones: muitosTelefones(MaxBillingPhones + 1)}, "no máximo 10 telefones"},
		{"Cc acima do teto", BillingContacts{Cc: muitosEmails(MaxBillingEmails + 1)}, "no máximo 20 e-mails em Cc"},
		{"telefone com 16 dígitos", BillingContacts{Phones: []string{"1234567890123456"}}, "telefone inválido"},
		{"e-mail acima de 254 caracteres", BillingContacts{To: []string{strings.Repeat("a", 250) + "@x.test"}}, "e-mail inválido em Para"},
		{"telefone acima de 40 caracteres", BillingContacts{Phones: []string{strings.Repeat("(", 40) + "12345678"}}, "telefone inválido"},
		{"e-mail começando com ponto", BillingContacts{To: []string{".a@x.test"}}, "e-mail inválido em Para"},
		{"e-mail terminando o local com ponto", BillingContacts{To: []string{"a.@x.test"}}, "e-mail inválido em Para"},
		{"e-mail com dois pontos seguidos", BillingContacts{To: []string{"a..b@x.test"}}, "e-mail inválido em Para"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			_, err := NormalizeBillingContacts(c.in)
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrInvalidBillingContacts), "o handler decide 400 por este erro")
			require.Contains(t, err.Error(), c.trecho)
		})
	}
}

func muitosEmails(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "opec" + strings.Repeat("x", i+1) + "@radio.test"
	}
	return out
}

func muitosTelefones(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "(47) 3032-73" + string(rune('0'+i/10)) + string(rune('0'+i%10))
	}
	return out
}

func TestNormalizeBillingContacts_TelefoneRepetidoEmOutroFormato(t *testing.T) {
	got, err := NormalizeBillingContacts(BillingContacts{Phones: []string{"1155550101", "(11) 5555-0101", "47 3032 7361"}})
	require.NoError(t, err)
	require.Equal(t, []string{"1155550101", "47 3032 7361"}, got.Phones, "dedup pelos dígitos, fica a primeira forma")
}

func TestNormalizeBillingContacts_FronteiraDosTetos(t *testing.T) {
	email := func(n int) string { return strings.Repeat("a", n-len("@x.test")) + "@x.test" }
	fone := func(n int) string { return strings.Repeat("(", n-8) + "12345678" }
	_, err := NormalizeBillingContacts(BillingContacts{To: []string{email(254)}, Phones: []string{fone(40)}})
	require.NoError(t, err, "254 e 40 cabem")
	_, err = NormalizeBillingContacts(BillingContacts{To: []string{email(255)}})
	require.ErrorIs(t, err, ErrInvalidBillingContacts, "e-mail de 255")
	_, err = NormalizeBillingContacts(BillingContacts{Phones: []string{fone(41)}})
	require.ErrorIs(t, err, ErrInvalidBillingContacts, "telefone de 41")
}
