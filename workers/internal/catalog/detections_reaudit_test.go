package catalog

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ListApprovedWithEvidence alimenta o reparo histórico da arbitragem por
// cobertura (cmd/redisambiguate-coverage): só pode devolver o que a máquina tem
// direito de rever — aprovada, automática e com clipe.
func TestDetections_ListApprovedWithEvidence(t *testing.T) {
	w := covCSeedWorld(t, "reaudit")
	dets := NewDetections(w.pool)
	user := covCUser(t, w)

	set := func(id uuid.UUID, sql string, args ...any) {
		t.Helper()
		_, err := w.pool.Exec(w.ctx, `UPDATE detections SET `+sql+` WHERE id = $1`, append([]any{id}, args...)...)
		require.NoError(t, err)
	}
	withClip := func(minute int) uuid.UUID {
		id := covCInsertDet(t, w, w.mat, w.station, covCDay(minute), "in_slot")
		set(id, `evidence_key = 'evidences/x.m4a', evidence_status = 'available'`)
		return id
	}

	ok1, ok2 := withClip(0), withClip(10)
	semClipe := covCInsertDet(t, w, w.mat, w.station, covCDay(20), "in_slot")
	retratada := withClip(30)
	set(retratada, `retracted_at = now()`)
	ignorada := withClip(40)
	set(ignorada, `ignored_at = now()`)
	rejeitada := withClip(50)
	set(rejeitada, `evidence_status = 'audit_rejected'`)
	manual := withClip(60)
	set(manual, `manual_at = now(), manual_by = $2`, user)
	// Registrado por último, roda primeiro: solta a FK antes de covCUser apagar o usuário.
	t.Cleanup(func() {
		w.pool.Exec(w.ctx, `UPDATE detections SET manual_at = NULL, manual_by = NULL WHERE manual_by = $1`, user)
	})

	ids := func(f ReauditFilter) []uuid.UUID {
		t.Helper()
		f.StationID = &w.station
		rows, err := dets.ListApprovedWithEvidence(w.ctx, f)
		require.NoError(t, err)
		out := make([]uuid.UUID, len(rows))
		for i, r := range rows {
			out[i] = r.ID
			assert.Equal(t, w.mat, r.CommercialID)
			assert.Equal(t, "evidences/x.m4a", r.EvidenceKey)
			assert.NotZero(t, r.ShortID)
		}
		return out
	}

	assert.Equal(t, []uuid.UUID{ok1, ok2}, ids(ReauditFilter{}),
		"só aprovada + automática + com clipe, em ordem cronológica; fora: %v", []uuid.UUID{semClipe, retratada, ignorada, rejeitada, manual})

	since := covCDay(5)
	assert.Equal(t, []uuid.UUID{ok2}, ids(ReauditFilter{Since: &since}))
	until := covCDay(5)
	assert.Equal(t, []uuid.UUID{ok1}, ids(ReauditFilter{Until: &until}))
	assert.Equal(t, []uuid.UUID{ok1}, ids(ReauditFilter{Limit: 1}))
	assert.Equal(t, []uuid.UUID{ok1, ok2}, ids(ReauditFilter{CampaignID: &w.camp, MaterialID: &w.mat}))
	other := uuid.New()
	assert.Empty(t, ids(ReauditFilter{CampaignID: &other}))

	_, err := dets.ListApprovedWithEvidence(covCCancelled(), ReauditFilter{})
	require.Error(t, err, "falha de banco sobe como erro, não como lista vazia")
}
