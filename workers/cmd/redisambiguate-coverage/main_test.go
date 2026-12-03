package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/catalog"
	"radiocheck/internal/evidence"
)

// ───────────────────────── flags ─────────────────────────

func TestParseFlags(t *testing.T) {
	camp, mat, st := uuid.New(), uuid.New(), uuid.New()

	t.Run("sem escopo: recusa", func(t *testing.T) {
		_, err := parseFlags(nil, &bytes.Buffer{})
		require.ErrorContains(t, err, "sem escopo")
		_, err = parseFlags([]string{"--apply"}, &bytes.Buffer{})
		require.ErrorContains(t, err, "sem escopo", "--apply sozinho não é escopo")
		_, err = parseFlags([]string{"--limit", "10"}, &bytes.Buffer{})
		require.ErrorContains(t, err, "sem escopo", "--limit sozinho não é escopo")
	})

	t.Run("--all sem escopo exige --yes", func(t *testing.T) {
		_, err := parseFlags([]string{"--all"}, &bytes.Buffer{})
		require.ErrorContains(t, err, "--yes")
		o, err := parseFlags([]string{"--all", "--yes"}, &bytes.Buffer{})
		require.NoError(t, err)
		assert.Equal(t, catalog.ReauditFilter{}, o.filter)
	})

	t.Run("escopo completo; dry-run é o default", func(t *testing.T) {
		o, err := parseFlags([]string{
			"--campaign", camp.String(), "--material", mat.String(), "--station", st.String(),
			"--since", "2026-12-01", "--until", "2026-12-03T12:00:00Z", "--limit", "50",
		}, &bytes.Buffer{})
		require.NoError(t, err)
		assert.False(t, o.apply, "sem --apply nada é escrito")
		assert.False(t, o.verbose)
		assert.Equal(t, camp, *o.filter.CampaignID)
		assert.Equal(t, mat, *o.filter.MaterialID)
		assert.Equal(t, st, *o.filter.StationID)
		assert.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), *o.filter.Since)
		assert.Equal(t, time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), *o.filter.Until)
		assert.Equal(t, 50, o.filter.Limit)
	})

	t.Run("--apply e --verbose", func(t *testing.T) {
		o, err := parseFlags([]string{"--since", "2026-12-01", "--apply", "--verbose"}, &bytes.Buffer{})
		require.NoError(t, err)
		assert.True(t, o.apply)
		assert.True(t, o.verbose)
	})

	t.Run("valores inválidos dizem qual flag", func(t *testing.T) {
		for flagName, args := range map[string][]string{
			"campaign": {"--campaign", "nao-e-uuid"},
			"material": {"--material", "x"},
			"station":  {"--station", "x"},
			"since":    {"--since", "ontem"},
			"until":    {"--until", "32/12/2026"},
		} {
			_, err := parseFlags(args, &bytes.Buffer{})
			require.ErrorContains(t, err, "--"+flagName)
		}
	})

	t.Run("flag desconhecida e --help", func(t *testing.T) {
		_, err := parseFlags([]string{"--nao-existe"}, &bytes.Buffer{})
		require.Error(t, err)
		_, err = parseFlags([]string{"--help"}, &bytes.Buffer{})
		require.ErrorIs(t, err, flag.ErrHelp)
	})
}

// ───────────────────────── laço ─────────────────────────

type fakeLister struct {
	dets []catalog.ReauditDetection
	err  error
	got  catalog.ReauditFilter
}

func (f *fakeLister) ListApprovedWithEvidence(_ context.Context, flt catalog.ReauditFilter) ([]catalog.ReauditDetection, error) {
	f.got = flt
	return f.dets, f.err
}

// fakeArbiter decide pela evidence_key da detecção (a "resposta" de cada linha).
type fakeArbiter struct {
	previews, applies int
	failApply         bool // o apply devolve changed=false mesmo quando devia mudar
}

func (a *fakeArbiter) LoadEvidencePCM(_ context.Context, key string) ([]float32, error) {
	if key == "sem-clipe" {
		return nil, errors.New("NoSuchKey")
	}
	return []float32{0.1}, nil
}

func (a *fakeArbiter) decide(key string) (evidence.CoveragePreview, error) {
	switch key {
	case "erro-audit":
		return evidence.CoveragePreview{}, errors.New("sem master")
	case evidence.CoverageKeep:
		return evidence.CoveragePreview{Action: evidence.CoverageKeep, SelfCoverage: 0.71}, nil
	default:
		return evidence.CoveragePreview{Action: key, SelfShortID: 492, SelfCoverage: 0.12,
			WinnerShortID: 491, WinnerCoverage: 0.66}, nil
	}
}

// keyedArbiter liga a decisão à evidence_key carregada por último (o laço é
// sequencial: carrega o clipe e decide em seguida).
type keyedArbiter struct {
	fakeArbiter
	lastKey string
}

func (a *keyedArbiter) LoadEvidencePCM(ctx context.Context, key string) ([]float32, error) {
	a.lastKey = key
	return a.fakeArbiter.LoadEvidencePCM(ctx, key)
}

func (a *keyedArbiter) PreviewCoverageDecision(_ context.Context, _ uuid.UUID, _ time.Time, _, _ uuid.UUID, _ []float32) (evidence.CoveragePreview, error) {
	a.previews++
	return a.decide(a.lastKey)
}

func (a *keyedArbiter) RedisambiguateByCoverage(_ context.Context, _ uuid.UUID, _ time.Time, _, _ uuid.UUID, _ []float32) (evidence.CoveragePreview, bool, error) {
	a.applies++
	p, err := a.decide(a.lastKey)
	changed := err == nil && p.Action != evidence.CoverageKeep && p.Action != evidence.CoverageUnresolvable && !a.failApply
	return p, changed, err
}

func detsFor(keys ...string) []catalog.ReauditDetection {
	out := make([]catalog.ReauditDetection, len(keys))
	for i, k := range keys {
		out[i] = catalog.ReauditDetection{
			ID: uuid.New(), StationID: uuid.New(), CommercialID: uuid.New(), ShortID: 492, EvidenceKey: k,
			DetectedAt: time.Date(2026, 12, 2, 15, 0, i, 0, time.UTC),
		}
	}
	return out
}

func TestProcess_DryRunNaoEscreveEResume(t *testing.T) {
	l := &fakeLister{dets: detsFor(
		evidence.CoverageKeep, evidence.CoverageRetractDuplicate, evidence.CoverageRestoreWinner,
		evidence.CoverageReattribute, evidence.CoverageUnresolvable, "sem-clipe", "erro-audit",
	)}
	a := &keyedArbiter{}
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var out, errOut bytes.Buffer

	code := process(context.Background(), options{filter: catalog.ReauditFilter{Since: &since}}, l, a, &out, &errOut)

	assert.Equal(t, 0, code)
	assert.Equal(t, &since, l.got.Since, "o filtro da linha de comando chega no catálogo")
	assert.Equal(t, 6, a.previews, "todas menos a que não tem clipe")
	assert.Zero(t, a.applies, "dry-run NUNCA chama o caminho que escreve")

	s := out.String()
	assert.Contains(t, s, "[DRY-RUN]: 7 detecções")
	assert.Contains(t, s, "sid=492 cov=0.12  ->  sid=491 cov=0.66", "a linha mostra de onde pra onde, com as coberturas")
	assert.NotContains(t, s, "cov=0.71", "linha 'keep' só aparece com --verbose")
	for _, want := range []string{"keep               1", "retract_duplicate  1", "restore_winner     1",
		"reattribute        1", "unresolvable       1", "skip_clip          1", "skip_audit         1"} {
		assert.Contains(t, s, want)
	}
	assert.Contains(t, s, "nada foi escrito")
	assert.Contains(t, errOut.String(), "clipe não carregou")
	assert.Contains(t, errOut.String(), "sem master")
}

func TestProcess_Verbose_MostraKeep(t *testing.T) {
	l := &fakeLister{dets: detsFor(evidence.CoverageKeep)}
	var out bytes.Buffer
	code := process(context.Background(), options{verbose: true}, l, &keyedArbiter{}, &out, &bytes.Buffer{})
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "cov=0.71")
	assert.NotContains(t, out.String(), "->", "keep não tem vencedor")
}

func TestProcess_Apply(t *testing.T) {
	t.Run("aplica e sai 0", func(t *testing.T) {
		l := &fakeLister{dets: detsFor(evidence.CoverageKeep, evidence.CoverageRetractDuplicate, evidence.CoverageUnresolvable)}
		a := &keyedArbiter{}
		var out bytes.Buffer
		code := process(context.Background(), options{apply: true}, l, a, &out, &bytes.Buffer{})
		assert.Equal(t, 0, code)
		assert.Equal(t, 3, a.applies)
		assert.Zero(t, a.previews)
		assert.Contains(t, out.String(), "[APPLY]")
		assert.NotContains(t, out.String(), "nada foi escrito")
		assert.NotContains(t, out.String(), "apply_failed")
	})

	t.Run("decidiu mudar e a escrita não aconteceu: apply_failed e sai 1", func(t *testing.T) {
		l := &fakeLister{dets: detsFor(evidence.CoverageReattribute, evidence.CoverageKeep)}
		a := &keyedArbiter{fakeArbiter: fakeArbiter{failApply: true}}
		var out bytes.Buffer
		code := process(context.Background(), options{apply: true}, l, a, &out, &bytes.Buffer{})
		assert.Equal(t, 1, code)
		assert.Contains(t, out.String(), "apply_failed       1")
		assert.Contains(t, out.String(), "keep               1", "a falha de uma não interrompe as outras")
	})
}

func TestProcess_FalhaAoListarEInterrupcao(t *testing.T) {
	t.Run("catálogo fora do ar: sai 1 sem processar", func(t *testing.T) {
		var out, errOut bytes.Buffer
		a := &keyedArbiter{}
		code := process(context.Background(), options{}, &fakeLister{err: errors.New("db down")}, a, &out, &errOut)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut.String(), "db down")
		assert.Zero(t, a.previews)
	})

	t.Run("interrompido (Ctrl+C): para, ainda imprime o resumo e sai 1", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var out, errOut bytes.Buffer
		a := &keyedArbiter{}
		code := process(ctx, options{apply: true}, &fakeLister{dets: detsFor(evidence.CoverageReattribute)}, a, &out, &errOut)
		assert.Equal(t, 1, code)
		assert.Zero(t, a.applies, "nada é escrito depois da interrupção")
		assert.Contains(t, errOut.String(), "interrompido em 0/1")
		assert.True(t, strings.Contains(out.String(), "resumo [APPLY]"))
	})
}
