package evidence

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regressão do incidente 2026-12-03 (corte de 15s 100% contido no de 30s).
//
// O cenário de prod: o 15s novo é 100% contido no 30s, então quando o 15s toca os
// dois confirmam e a v1 (duração) fica com o 30s. A arbitragem por cobertura
// (§18.2.2-v2) deveria corrigir — mas o cliente tinha um 15s APOSENTADO (ainda
// vinculado à campanha, com zero emissoras) acusticamente igual ao 15s novo e com
// short_id menor. Ele empatava em cobertura, vencia o desempate, não resolvia pra
// campanha nenhuma e a v2 desistia ("winner has no resolvable campaign").
// Resultado medido: 15s contado como 30s, ou em dobro (15s + 30s no mesmo segundo).
//
// retiredTwinWorld monta exatamente isso. O aposentado é criado ANTES do 15s novo
// (short_id menor) e com o MESMO áudio (empate perfeito de cobertura).
type retiredTwinWorld struct {
	*covEWorld
	retired uuid.UUID
	clip    []float32
}

func newRetiredTwinWorld(t *testing.T) *retiredTwinWorld {
	t.Helper()
	ctx, pool := covEDB(t)
	pcm30 := covESynth(301, 30)
	clip := pcm30[:15*16000] // o 15s é um pedaço do 30s

	w := &covEWorld{ctx: ctx, pool: pool, at: time.Now().UTC().Add(-time.Hour).Truncate(time.Second)}
	w.client = covESeedClient(t, ctx, pool)
	w.camp = covESeedCampaign(t, ctx, pool, w.client)
	w.station = covESeedStation(t, ctx, pool)

	retired, retiredShort := covESeedMaterial(t, ctx, pool, w.client, "15s aposentado", 15, "", clip)
	// Como em prod: o vínculo com a campanha continua, mas sem emissora nenhuma.
	_, err := pool.Exec(ctx,
		`INSERT INTO campaign_materials (campaign_id, material_id, target_stations) VALUES ($1, $2, '{}')`,
		w.camp, retired)
	require.NoError(t, err)

	w.self, w.selfShrt = covESeedMaterial(t, ctx, pool, w.client, "30s", 30, "", pcm30)
	w.sib, w.sibShrt = covESeedMaterial(t, ctx, pool, w.client, "15s novo", 15, "", clip)
	covELink(t, ctx, pool, w.camp, w.self, w.station)
	covELink(t, ctx, pool, w.camp, w.sib, w.station)
	require.Less(t, retiredShort, w.sibShrt, "pré-condição do incidente: o aposentado tem short_id menor")

	w.svc = covENewService(pool, covESvcOpts{Auditor: true, ByCoverage: true})
	rw := &retiredTwinWorld{covEWorld: w, retired: retired, clip: clip}
	rw.aud = w.svc.auditor
	require.InDelta(t, rw.coverage(t, retired, clip), rw.coverage(t, w.sib, clip), 0.001,
		"pré-condição do incidente: o aposentado empata em cobertura com o 15s que tocou")
	return rw
}

func TestRetiredTwin_PassPath(t *testing.T) {
	t.Run("dupla contagem: 15s e 30s vivos no mesmo segundo → a row falsa do 30s é retratada", func(t *testing.T) {
		w := newRetiredTwinWorld(t)
		fake30 := w.seedSelfDet(t, covEDetOpts{})
		real15 := w.seedSibDet(t, 0, covEDetOpts{Status: "available"})

		got := w.svc.reattributeByCoverage(w.ctx, fake30, w.at, w.station, w.self, w.coverage(t, w.self, w.clip), w.clip)

		require.True(t, got, "o gêmeo aposentado não pode travar a arbitragem")
		assert.True(t, w.det(t, fake30).Retracted, "a row do 30s era a mesma tocada: sai da contagem")
		assert.False(t, w.det(t, real15).Retracted, "o 15s que tocou segue contando, uma vez só")
		assert.Equal(t, w.sib, w.det(t, real15).CommercialID)
	})

	t.Run("15s retratado pela v1: restaura o 15s e retrata o 30s", func(t *testing.T) {
		w := newRetiredTwinWorld(t)
		fake30 := w.seedSelfDet(t, covEDetOpts{})
		real15 := w.seedSibDet(t, 0, covEDetOpts{Status: "available", Retracted: true})

		got := w.svc.reattributeByCoverage(w.ctx, fake30, w.at, w.station, w.self, w.coverage(t, w.self, w.clip), w.clip)

		require.True(t, got)
		assert.False(t, w.det(t, real15).Retracted, "15s restaurado")
		assert.True(t, w.det(t, fake30).Retracted, "30s falso retratado")
	})

	t.Run("15s suprimido pela v1 (sem row): a row do 30s é reatribuída ao 15s NOVO, nunca ao aposentado", func(t *testing.T) {
		w := newRetiredTwinWorld(t)
		fake30 := w.seedSelfDet(t, covEDetOpts{})

		got := w.svc.reattributeByCoverage(w.ctx, fake30, w.at, w.station, w.self, w.coverage(t, w.self, w.clip), w.clip)

		require.True(t, got)
		d := w.det(t, fake30)
		assert.Equal(t, w.sib, d.CommercialID, "vai pro 15s vinculado a esta emissora")
		assert.NotEqual(t, w.retired, d.CommercialID)
		assert.False(t, d.Retracted)
		assert.Equal(t, map[uuid.UUID]uuid.UUID{w.camp: w.sib}, covEProjections(t, w.ctx, w.pool, fake30),
			"a projeção canônica acompanha")
	})

	t.Run("30s de verdade no ar: o aposentado não rouba nem atrapalha", func(t *testing.T) {
		w := newRetiredTwinWorld(t)
		full := covESynth(301, 30)
		real30 := w.seedSelfDet(t, covEDetOpts{})

		got := w.svc.reattributeByCoverage(w.ctx, real30, w.at, w.station, w.self, w.coverage(t, w.self, full), full)

		assert.False(t, got)
		assert.Equal(t, w.self, w.det(t, real30).CommercialID)
		assert.False(t, w.det(t, real30).Retracted)
	})
}

func TestRetiredTwin_RejectPath(t *testing.T) {
	// Mesma armadilha no caminho de rejeição (§18.2.2-v2c): a row do 30s reprovou
	// no audit e o 15s não tem row. O vencedor tem de ser o 15s elegível.
	w := newRetiredTwinWorld(t)
	rejected30 := w.seedSelfDet(t, covEDetOpts{Status: "audit_rejected"})

	// Cobertura "reprovada" informada baixa, como no reject-path real.
	w.svc.recoverRejectedByCoverage(w.ctx, rejected30, w.at, w.station, w.self, 0.10, w.clip)

	d := w.det(t, rejected30)
	assert.Equal(t, w.sib, d.CommercialID, "reatribuída ao 15s vinculado a esta emissora")
	assert.Equal(t, "missing", d.Status)
}

// ───────────── reparo histórico (cmd/redisambiguate-coverage) ─────────────

func TestRedisambiguateByCoverage_PreviewEApplyDecidemIgual(t *testing.T) {
	cases := []struct {
		name   string
		winner *covEDetOpts // row do 15s que tocou (nil = suprimido, sem row)
		want   string
	}{
		{"15s já conta: a row do 30s é duplicata", &covEDetOpts{Status: "available"}, CoverageRetractDuplicate},
		{"15s retratado com evidência: restaura", &covEDetOpts{Status: "available", Retracted: true}, CoverageRestoreWinner},
		{"15s sem row: reatribui", nil, CoverageReattribute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newRetiredTwinWorld(t)
			fake30 := w.seedSelfDet(t, covEDetOpts{})
			var real15 uuid.UUID
			if tc.winner != nil {
				real15 = w.seedSibDet(t, 0, *tc.winner)
			}

			// dry-run: decide e NÃO escreve nada.
			p, err := w.svc.PreviewCoverageDecision(w.ctx, fake30, w.at, w.station, w.self, w.clip)
			require.NoError(t, err)
			assert.Equal(t, tc.want, p.Action)
			assert.Equal(t, w.selfShrt, p.SelfShortID)
			assert.Equal(t, w.sibShrt, p.WinnerShortID, "o vencedor é o 15s elegível, nunca o aposentado")
			assert.Greater(t, p.WinnerCoverage, p.SelfCoverage*1.5)
			before := w.det(t, fake30)
			assert.Equal(t, w.self, before.CommercialID, "preview não reatribui")
			assert.False(t, before.Retracted, "preview não retrata")

			// --apply: mesma decisão, agora escrita.
			got, changed, err := w.svc.RedisambiguateByCoverage(w.ctx, fake30, w.at, w.station, w.self, w.clip)
			require.NoError(t, err)
			assert.Equal(t, p, got, "apply decide exatamente o que o preview mostrou")
			assert.True(t, changed)

			after := w.det(t, fake30)
			switch tc.want {
			case CoverageReattribute:
				assert.Equal(t, w.sib, after.CommercialID)
				assert.False(t, after.Retracted)
			default:
				assert.True(t, after.Retracted, "a row falsa do 30s sai da contagem")
				assert.False(t, w.det(t, real15).Retracted, "o 15s conta, uma vez")
			}

			// Idempotente: rodar de novo sobre o 15s que ficou não muda mais nada.
			survivor := real15
			if tc.want == CoverageReattribute {
				survivor = fake30
			}
			again, changed, err := w.svc.RedisambiguateByCoverage(w.ctx, survivor, w.at, w.station, w.sib, w.clip)
			require.NoError(t, err)
			assert.Equal(t, CoverageKeep, again.Action)
			assert.False(t, changed)
		})
	}

	t.Run("tocada certa: keep, nada escrito", func(t *testing.T) {
		w := newRetiredTwinWorld(t)
		full := covESynth(301, 30)
		real30 := w.seedSelfDet(t, covEDetOpts{})
		p, changed, err := w.svc.RedisambiguateByCoverage(w.ctx, real30, w.at, w.station, w.self, full)
		require.NoError(t, err)
		assert.Equal(t, CoverageKeep, p.Action)
		assert.False(t, changed)
		assert.Equal(t, w.self, w.det(t, real30).CommercialID)
	})

	t.Run("corte atribuído sem master: erro, nada escrito", func(t *testing.T) {
		w := newRetiredTwinWorld(t)
		det := w.seedSelfDet(t, covEDetOpts{})
		_, changed, err := w.svc.RedisambiguateByCoverage(w.ctx, det, w.at, w.station, uuid.New(), w.clip)
		require.Error(t, err)
		assert.False(t, changed)
	})
}

// O caminho inteiro do CLI: clipe salvo no S3 → PCM → mesma decisão.
func TestLoadEvidencePCM(t *testing.T) {
	w := newRetiredTwinWorld(t)
	s3 := covENewS3(t, false)
	const bucket, key = "evidence", "evidences/2026/12/01/x.m4a"
	s3.Put(bucket, key, "m4a-do-clipe")
	svc := covENewService(w.pool, covESvcOpts{Store: s3.Client(t, bucket), Auditor: true, ByCoverage: true})

	t.Run("baixa, decodifica e a arbitragem decide em cima do clipe salvo", func(t *testing.T) {
		covEInstallFakeFFmpeg(t)
		covEServePCM(t, w.clip) // o "ffmpeg" devolve o áudio do 15s
		fake30 := w.seedSelfDet(t, covEDetOpts{})

		pcm, err := svc.LoadEvidencePCM(w.ctx, key)
		require.NoError(t, err)
		require.Len(t, pcm, len(w.clip))

		p, changed, err := svc.RedisambiguateByCoverage(w.ctx, fake30, w.at, w.station, w.self, pcm)
		require.NoError(t, err)
		assert.Equal(t, CoverageReattribute, p.Action)
		assert.True(t, changed)
		assert.Equal(t, w.sib, w.det(t, fake30).CommercialID)
	})

	t.Run("clipe que não existe no bucket: erro", func(t *testing.T) {
		_, err := svc.LoadEvidencePCM(w.ctx, "evidences/nao-existe.m4a")
		require.Error(t, err)
	})

	t.Run("ffmpeg falha ou devolve vazio: erro, nunca PCM vazio", func(t *testing.T) {
		covENoFFmpeg(t)
		_, err := svc.LoadEvidencePCM(w.ctx, key)
		require.Error(t, err)

		covEInstallFakeFFmpeg(t) // sem covEServePCM: stdout vazio
		_, err = svc.LoadEvidencePCM(w.ctx, key)
		require.Error(t, err)
	})

	t.Run("sem storage configurado: erro", func(t *testing.T) {
		_, err := w.svc.LoadEvidencePCM(w.ctx, key)
		require.Error(t, err)
	})
}
