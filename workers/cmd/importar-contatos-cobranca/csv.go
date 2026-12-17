package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"radiocheck/internal/catalog"
)

// problema é uma linha do CSV que não entra, com o porquê.
type problema struct {
	Linha  int
	Motivo string
}

// leitura é o CSV de revisão já lido: os contatos por emissora (a união das
// linhas dela, C3, normalizada), na ordem da primeira aparição.
type leitura struct {
	PorEmissora map[uuid.UUID]catalog.BillingContacts
	Ordem       []uuid.UUID
	Linhas      map[uuid.UUID][]int
	Ignoradas   []problema // situacao = ignorar, ou sem emissora_id: não é erro
	Problemas   []problema // erro: se houver algum, nada é gravado
}

var colunasObrigatorias = []string{"emissora_id", "emails", "telefones", "situacao"}

// Dentro da célula de e-mails: ';', ',' ou espaço.
var separaEmails = regexp.MustCompile(`[;,\s]+`)

// leCSV lê o CSV de revisão. O erro é de CSV ilegível (sem cabeçalho, coluna
// faltando); problema de linha vai em Problemas.
func leCSV(conteudo []byte) (leitura, error) {
	conteudo = bytes.TrimPrefix(conteudo, []byte("\xef\xbb\xbf"))
	primeira, _, _ := bytes.Cut(conteudo, []byte("\n"))
	r := csv.NewReader(bytes.NewReader(conteudo))
	if bytes.Count(primeira, []byte(";")) > bytes.Count(primeira, []byte(",")) {
		r.Comma = ';' // o Excel pt-BR salva assim
	}
	r.FieldsPerRecord = 0 // o cabeçalho fixa o número de colunas; linha com outro número é problema
	cab, err := r.Read()
	if err != nil {
		return leitura{}, fmt.Errorf("cabeçalho: %w", err)
	}
	idx := map[string]int{}
	for i, c := range cab {
		nome := strings.ToLower(strings.TrimSpace(c))
		if _, repetida := idx[nome]; repetida && slices.Contains(colunasObrigatorias, nome) {
			return leitura{}, fmt.Errorf("a coluna %q aparece mais de uma vez no cabeçalho", nome)
		}
		idx[nome] = i
	}
	for _, c := range colunasObrigatorias {
		if _, ok := idx[c]; !ok {
			return leitura{}, fmt.Errorf("falta a coluna %q no cabeçalho", c)
		}
	}
	campo := func(reg []string, nome string) string {
		if i := idx[nome]; i < len(reg) {
			return strings.TrimSpace(reg[i])
		}
		return ""
	}

	l := leitura{PorEmissora: map[uuid.UUID]catalog.BillingContacts{}, Linhas: map[uuid.UUID][]int{}}
	for {
		reg, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var pe *csv.ParseError
			linha := 0
			if errors.As(err, &pe) {
				linha = pe.Line
			}
			l.Problemas = append(l.Problemas, problema{linha, motivoDeLinhaIlegivel(err)})
			continue
		}
		linha, _ := r.FieldPos(0)
		if strings.TrimSpace(strings.Join(reg, "")) == "" {
			continue
		}
		situacao := strings.ToLower(campo(reg, "situacao"))
		idTexto := campo(reg, "emissora_id")
		if !slices.Contains(situacoesValidas, situacao) {
			l.Problemas = append(l.Problemas, problema{linha, motivoDeSituacao(situacao)})
			continue
		}
		if situacao == "ignorar" {
			l.Ignoradas = append(l.Ignoradas, problema{linha, "situacao = ignorar"})
			continue
		}
		if idTexto == "" {
			l.Ignoradas = append(l.Ignoradas, problema{linha, "sem emissora_id (situacao " + situacao + ")"})
			continue
		}
		id, err := uuid.Parse(idTexto)
		if err != nil {
			l.Problemas = append(l.Problemas, problema{linha, fmt.Sprintf("emissora_id não é um uuid (texto de %d caracteres)", utf8.RuneCountInString(idTexto))})
			continue
		}
		emails := separaEmails.Split(campo(reg, "emails"), -1)
		telefones := strings.Split(campo(reg, "telefones"), ";")
		c, err := catalog.NormalizeBillingContacts(catalog.BillingContacts{To: emails, Phones: telefones})
		if err != nil {
			l.Problemas = append(l.Problemas, problema{linha, motivoDeContato(err, emails, telefones)})
			continue
		}
		if len(c.To) == 0 && len(c.Phones) == 0 {
			l.Ignoradas = append(l.Ignoradas, problema{linha, "sem e-mail nem telefone (situacao " + situacao + ")"})
			continue
		}
		if ant, ok := l.PorEmissora[id]; ok {
			u, err := catalog.NormalizeBillingContacts(catalog.BillingContacts{
				To: slices.Concat(ant.To, c.To), Phones: slices.Concat(ant.Phones, c.Phones),
			})
			if err != nil {
				l.Problemas = append(l.Problemas, problema{linha, "juntando com as linhas anteriores da mesma emissora: " + motivoDeContato(err, slices.Concat(ant.To, c.To), slices.Concat(ant.Phones, c.Phones))})
				continue
			}
			c = u
		} else {
			l.Ordem = append(l.Ordem, id)
		}
		l.PorEmissora[id] = c
		l.Linhas[id] = append(l.Linhas[id], linha)
	}
	return l, nil
}

var situacoesValidas = []string{"casou", "escolher", "nao_achou", "ignorar"}

// motivoDeSituacao: o valor só aparece se parecer um rótulo (letras, até 20):
// uma coluna deslocada não pode despejar um e-mail na saída.
func motivoDeSituacao(s string) string {
	const dica = "use casou, escolher, nao_achou ou ignorar"
	if s == "" {
		return "situacao vazia (" + dica + ")"
	}
	if len(s) <= 20 && regexp.MustCompile(`^[a-z_]+$`).MatchString(s) {
		return fmt.Sprintf("situacao %q não reconhecida (%s)", s, dica)
	}
	return fmt.Sprintf("situacao não reconhecida (texto de %d caracteres; %s)", utf8.RuneCountInString(s), dica)
}

// motivoDeLinhaIlegivel descreve o erro do leitor de CSV sem repassar o texto
// dele (que pode trazer pedaço da linha).
func motivoDeLinhaIlegivel(err error) string {
	switch {
	case errors.Is(err, csv.ErrFieldCount):
		return "linha ilegível: número de colunas diferente do cabeçalho"
	case errors.Is(err, csv.ErrBareQuote), errors.Is(err, csv.ErrQuote):
		return "linha ilegível: aspas soltas ou sem fechar"
	default:
		return "linha ilegível"
	}
}

// motivoDeContato é a mensagem do COMANDO para um contato recusado: o catálogo
// (que a tela usa) cita o valor cru; aqui ele sai mascarado, porque esta saída
// vai parar no chat. Acha qual item falhou revalidando um a um.
func motivoDeContato(err error, emails, telefones []string) string {
	if !errors.Is(err, catalog.ErrInvalidBillingContacts) {
		return "contato recusado"
	}
	for _, e := range emails {
		if strings.TrimSpace(e) == "" {
			continue
		}
		if _, err := catalog.NormalizeBillingContacts(catalog.BillingContacts{To: []string{e}}); err != nil {
			return "e-mail inválido: " + mascaraEmail(e)
		}
	}
	for _, p := range telefones {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if _, err := catalog.NormalizeBillingContacts(catalog.BillingContacts{Phones: []string{p}}); err != nil {
			return "telefone inválido: " + mascaraTelefone(p)
		}
	}
	return fmt.Sprintf("contatos demais para uma emissora (no máximo %d e-mails e %d telefones)", catalog.MaxBillingEmails, catalog.MaxBillingPhones)
}

// mascaraEmail: primeira letra do local + *** + @domínio ("f***@radio-a.test").
// Sem @, só a primeira letra e ***.
func mascaraEmail(e string) string {
	e = strings.TrimSpace(e)
	local, dominio, temArroba := strings.Cut(e, "@")
	r, _ := utf8.DecodeRuneInString(local)
	ini := ""
	if r != utf8.RuneError {
		ini = string(r)
	}
	if !temArroba {
		return ini + "***"
	}
	return ini + "***@" + dominio
}

// mascaraTelefone: só os dois últimos dígitos ("***02").
func mascaraTelefone(p string) string {
	var d []rune
	for _, r := range p {
		if r >= '0' && r <= '9' {
			d = append(d, r)
		}
	}
	if len(d) > 2 {
		d = d[len(d)-2:]
	}
	return "***" + string(d)
}
