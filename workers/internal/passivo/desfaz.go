package passivo

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"radiocheck/internal/catalog"
)

// ResultadoDesfazer é o relatório de uma campanha no --desfazer.
type ResultadoDesfazer struct {
	campanha
	manuais  int            // manuais do passivo achadas
	apagadas int            // só com Aplicar
	sobra    int            // só com Aplicar: o déficit antes do corte depois de apagar
	autores  map[string]int // quem lançou (manual_by): "email (nome)" → manuais
}

// autor é a chave de quem lançou: "email (nome)", só o email sem nome, e o
// manual_by apagado (ON DELETE SET NULL) com o aviso.
func autor(email, nome string) string {
	switch {
	case email == "":
		return "(usuário apagado: manual_by vazio)"
	case nome == "":
		return email
	default:
		return email + " (" + nome + ")"
	}
}

type manualDoPassivo struct {
	id         uuid.UUID
	detectedAt time.Time
}

// Desfaz conta (ensaio) ou apaga as manuais do passivo: manual_note = Nota e
// detected_at antes do corte (meia-noite de São Paulo). Apaga uma a uma por
// catalog.DeleteManual, que refecha a célula-dia na mesma transação: a vaga
// volta a ser déficit e a tocada fora da faixa que tinha virado bonus volta a
// out_slot. Não filtra cancelada: o que foi lançado sai, mesmo que a campanha
// tenha sido cancelada depois. Reentrante como o Lanca. Com op.Aplicar, pega a
// mesma trava do Lanca antes de ler: lançar e desfazer nunca correm juntos.
func Desfaz(ctx context.Context, pool *pgxpool.Pool, op Opcoes, progresso io.Writer) ([]ResultadoDesfazer, error) {
	if op.Aplicar {
		solta, err := trava(ctx, pool)
		if err != nil {
			return nil, err
		}
		defer solta()
	}
	var ator *uuid.UUID // --ator no --desfazer: filtro (só as manuais dele)
	if op.Ator != uuid.Nil {
		ator = &op.Ator
	}
	rows, err := pool.Query(ctx, `
SELECT d.id, d.detected_at, c.id, c.name, COALESCE(cl.name, ''), c.status,
       to_char(c.start_date, 'YYYY-MM-DD'), to_char(c.end_date, 'YYYY-MM-DD'),
       COALESCE(u.email, ''), COALESCE(u.name, '')
FROM detections d
JOIN campaigns c ON c.id = d.campaign_id
LEFT JOIN clients cl ON cl.id = c.client_id
LEFT JOIN users u ON u.id = d.manual_by
WHERE d.manual_at IS NOT NULL
  AND d.manual_note = $1
  AND d.detected_at < ($2::date + time '00:00') AT TIME ZONE 'America/Sao_Paulo'
  AND ($3::uuid IS NULL OR d.campaign_id = $3::uuid)
  AND ($4::uuid IS NULL OR d.manual_by = $4::uuid)
ORDER BY lower(COALESCE(cl.name, '')), lower(c.name), c.id, d.detected_at`, Nota, op.Corte, op.So, ator)
	if err != nil {
		return nil, fmt.Errorf("manuais do passivo: %w", err)
	}
	var out []ResultadoDesfazer
	var porCampanha [][]manualDoPassivo
	for rows.Next() {
		var m manualDoPassivo
		var c campanha
		var email, nome string
		if err := rows.Scan(&m.id, &m.detectedAt, &c.id, &c.nome, &c.cliente, &c.status, &c.inicio, &c.fim,
			&email, &nome); err != nil {
			rows.Close()
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].id != c.id {
			out = append(out, ResultadoDesfazer{campanha: c, autores: map[string]int{}})
			porCampanha = append(porCampanha, nil)
		}
		i := len(out) - 1
		out[i].manuais++
		out[i].autores[autor(email, nome)]++
		porCampanha[i] = append(porCampanha[i], m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !op.Aplicar {
		return out, nil
	}

	dets := catalog.NewDetections(pool)
	lote := max(op.Lote, 1)
	apagadas := 0
	for i := range out {
		for _, m := range porCampanha[i] {
			if err := dets.DeleteManual(ctx, m.id, m.detectedAt); err != nil {
				return out, fmt.Errorf("apagar %s (%q): %w", m.id, out[i].nome, err)
			}
			out[i].apagadas++
			apagadas++
			if apagadas%lote == 0 {
				fmt.Fprintf(progresso, "  … %d manuais apagadas\n", apagadas)
				if err := espera(ctx, op.Pausa); err != nil {
					return out, err
				}
			}
		}
		sobra, err := deficitAntesDoCorte(ctx, pool, out[i].id, op.Corte)
		if err != nil {
			return out, fmt.Errorf("déficit de %q depois de desfazer: %w", out[i].nome, err)
		}
		out[i].sobra = sobra
	}
	return out, nil
}

// ImprimeDesfazer escreve o relatório do --desfazer.
func ImprimeDesfazer(w io.Writer, op Opcoes, res []ResultadoDesfazer) {
	modo := "ENSAIO DO DESFAZER (nada foi apagado)"
	if op.Aplicar {
		modo = "DESFEITO"
	}
	fmt.Fprintf(w, "\n=== passivo-plataforma-anterior · %s · corte %s ===\n", modo, op.Corte)
	fmt.Fprintf(w, "manuais com a nota %q e detected_at antes do corte\n", Nota)
	if op.Ator != uuid.Nil {
		fmt.Fprintf(w, "só as de manual_by = %s (--ator)\n", op.Ator)
	}
	var manuais, apagadas, sobra int
	autores := map[string]int{}
	for _, r := range res {
		for a, n := range r.autores {
			autores[a] += n
		}
		fmt.Fprintf(w, "\n%s · %s (%s) · %s\n", r.cliente, r.nome, r.status, r.id)
		if op.Aplicar {
			fmt.Fprintf(w, "  manuais apagadas: %d de %d · déficit antes do corte agora: %d\n", r.apagadas, r.manuais, r.sobra)
		} else {
			fmt.Fprintf(w, "  manuais do passivo: %d\n", r.manuais)
		}
		manuais += r.manuais
		apagadas += r.apagadas
		sobra += r.sobra
	}
	if len(autores) > 0 {
		nomes := make([]string, 0, len(autores))
		for a := range autores {
			nomes = append(nomes, a)
		}
		sort.Strings(nomes)
		fmt.Fprintln(w, "\npor quem lançou (manual_by):")
		for _, a := range nomes {
			fmt.Fprintf(w, "  %s: %d\n", a, autores[a])
		}
	}
	if op.Aplicar {
		fmt.Fprintf(w, "\nDESFEITO: %d de %d manual(is) apagada(s) em %d campanha(s) · déficit antes do corte agora: %d\n",
			apagadas, manuais, len(res), sobra)
		return
	}
	fmt.Fprintf(w, "\nTOTAL: %d manual(is) do passivo em %d campanha(s). ENSAIO DO DESFAZER: nada foi apagado. Para apagar: --desfazer --aplicar.\n",
		manuais, len(res))
}
