package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestBillingContacts_GetSemLinhaDevolveListasVazias(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Get-"+uuid.NewString()[:8])

	got, err := NewBillingContacts(pool).Get(ctx, st)
	require.NoError(t, err)
	require.Equal(t, st, got.StationID)
	require.Equal(t, []string{}, got.To)
	require.Equal(t, []string{}, got.Cc)
	require.Equal(t, []string{}, got.Phones)
	require.Nil(t, got.Source)
	require.Nil(t, got.UpdatedAt)

	b, err := json.Marshal(got)
	require.NoError(t, err)
	require.JSONEq(t, `{"station_id":"`+st.String()+`","to":[],"cc":[],"phones":[],"source":null,"updated_at":null,"updated_by":null}`, string(b))
}

func TestBillingContacts_GetEmissoraInexistente(t *testing.T) {
	ctx, pool := newTestDB(t)
	_, err := NewBillingContacts(pool).Get(ctx, uuid.New())
	require.True(t, errors.Is(err, pgx.ErrNoRows))
}

func TestBillingContacts_PutGravaNormalizadoComoTela(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Put-"+uuid.NewString()[:8])
	var user uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', 'admin') RETURNING id`,
		"cob-"+uuid.NewString()+"@teste.local").Scan(&user))
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })

	repo := NewBillingContacts(pool)
	got, err := repo.Put(ctx, st, BillingContacts{
		To: []string{" OPEC@radio.test"}, Cc: []string{"opec@radio.test", "gerente@radio.test"}, Phones: []string{"(11)  5555-0101"},
	}, &user)
	require.NoError(t, err)
	require.Equal(t, []string{"opec@radio.test"}, got.To)
	require.Equal(t, []string{"gerente@radio.test"}, got.Cc)
	require.Equal(t, []string{"(11) 5555-0101"}, got.Phones)
	require.Equal(t, "tela", *got.Source)
	require.Equal(t, user, *got.UpdatedBy)

	// updated_at tem de andar a cada Put.
	_, err = pool.Exec(ctx, `UPDATE station_billing_contacts SET updated_at = '2020-01-01' WHERE station_id = $1`, st)
	require.NoError(t, err)
	// Put de novo troca tudo (não junta).
	got, err = repo.Put(ctx, st, BillingContacts{To: []string{"novo@radio.test"}}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"novo@radio.test"}, got.To)
	require.Equal(t, []string{}, got.Cc)
	require.Nil(t, got.UpdatedBy)
	require.True(t, got.UpdatedAt.After(time.Now().Add(-time.Hour)), "updated_at andou no Put")

	lido, err := repo.Get(ctx, st)
	require.NoError(t, err)
	require.Equal(t, got.To, lido.To)
}

func TestBillingContacts_PutRecusaSemGravar(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Rec-"+uuid.NewString()[:8])
	repo := NewBillingContacts(pool)

	_, err := repo.Put(ctx, st, BillingContacts{To: []string{"não é e-mail"}}, nil)
	require.True(t, errors.Is(err, ErrInvalidBillingContacts))
	lido, err := repo.Get(ctx, st)
	require.NoError(t, err)
	require.Nil(t, lido.Source, "nada gravado")

	_, err = repo.Put(ctx, uuid.New(), BillingContacts{To: []string{"a@radio.test"}}, nil)
	require.True(t, errors.Is(err, pgx.ErrNoRows), "emissora inexistente vira ErrNoRows (404)")
}

func TestBillingContacts_InsertIfAbsentNuncaSobrescreve(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Ins-"+uuid.NewString()[:8])
	repo := NewBillingContacts(pool)
	insere := func(c BillingContacts) bool {
		t.Helper()
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		ok, err := InsertBillingContactsIfAbsent(ctx, tx, st, c)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
		return ok
	}

	require.True(t, insere(BillingContacts{To: []string{"Planilha@radio.test"}, Phones: []string{"(11) 5555-0101"}}))
	lido, err := repo.Get(ctx, st)
	require.NoError(t, err)
	require.Equal(t, "planilha", *lido.Source)
	require.Equal(t, []string{"planilha@radio.test"}, lido.To)

	require.False(t, insere(BillingContacts{To: []string{"outra@radio.test"}}), "já tem linha: pula")
	_, err = repo.Put(ctx, st, BillingContacts{To: []string{"tela@radio.test"}}, nil)
	require.NoError(t, err)
	lido, err = repo.Get(ctx, st)
	require.NoError(t, err)
	require.Equal(t, "tela", *lido.Source, "Put sobre linha da planilha vira tela")
	require.False(t, insere(BillingContacts{To: []string{"outra@radio.test"}}), "editado na tela: pula")
	lido, err = repo.Get(ctx, st)
	require.NoError(t, err)
	require.Equal(t, []string{"tela@radio.test"}, lido.To)
}

func TestBillingContacts_TabelaRecusaNullEOrigemDesconhecida(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Chk-"+uuid.NewString()[:8])
	_, err := pool.Exec(ctx, `INSERT INTO station_billing_contacts (station_id, emails_to, source) VALUES ($1, ARRAY['a@b.test', NULL], 'tela')`, st)
	require.Error(t, err, "NULL dentro do array")
	_, err = pool.Exec(ctx, `INSERT INTO station_billing_contacts (station_id, source) VALUES ($1, 'hub')`, st)
	require.Error(t, err, "origem fora de planilha/tela")
}

func TestBillingContacts_PutDistingueAFK(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Fk-"+uuid.NewString()[:8])
	repo := NewBillingContacts(pool)

	_, err := repo.Put(ctx, uuid.New(), BillingContacts{}, nil)
	require.True(t, errors.Is(err, pgx.ErrNoRows), "emissora inexistente: 404")

	ghost := uuid.New()
	_, err = repo.Put(ctx, st, BillingContacts{To: []string{"a@radio.test"}}, &ghost)
	require.Error(t, err)
	require.False(t, errors.Is(err, pgx.ErrNoRows), "usuário inexistente é erro comum (500), não 404")
}

func TestBillingContacts_InsertIfAbsentVazioNaoGravaLinha(t *testing.T) {
	ctx, pool := newTestDB(t)
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Vaz-"+uuid.NewString()[:8])
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	ok, err := InsertBillingContactsIfAbsent(ctx, tx, st, BillingContacts{To: []string{" "}})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.False(t, ok)
	lido, err := NewBillingContacts(pool).Get(ctx, st)
	require.NoError(t, err)
	require.Nil(t, lido.Source, "linha vazia de planilha faria a carga corrigida pular a emissora")

	// Só telefone já é contato: grava.
	tx, err = pool.Begin(ctx)
	require.NoError(t, err)
	ok, err = InsertBillingContactsIfAbsent(ctx, tx, st, BillingContacts{Phones: []string{"(11) 5555-0101"}})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.True(t, ok)
	lido, err = NewBillingContacts(pool).Get(ctx, st)
	require.NoError(t, err)
	require.Equal(t, "planilha", *lido.Source)
	require.Equal(t, []string{"(11) 5555-0101"}, lido.Phones)
}
