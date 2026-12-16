-- assertiveness_daily ganha o balde de manual DESCULPADA "plataforma anterior".
--
-- Até 01/09/2026 a operação conferia a veiculação em outra plataforma, e o
-- déficit daquele período foi lançado de uma vez como veiculação manual sem
-- áudio (cmd/passivo-plataforma-anterior; spec do hub
-- 2026-12-15-cs-falhas-a-confirmar-design §4.2–§4.3). Manual com detected_at
-- antes do corte cai neste balde, testado ANTES de todos os outros. A regra está
-- em workers/internal/assertiveness/compute.go (fonte) e
-- scripts/sql/assertividade.sql (verificação); o porquê, em
-- docs/features/assertiveness-metric.md.
--
-- Dado DERIVADO, e o DEFAULT 0 só existe para o ALTER não reescrever nada. Ver o
-- doc: o scheduler só recompõe de dois meses atrás em diante, então as linhas de
-- antes do corte continuam como foram calculadas na época.

ALTER TABLE assertiveness_daily
    ADD COLUMN IF NOT EXISTS x_before_cutoff INT NOT NULL DEFAULT 0;  -- manual de antes de 01/09/2026: plataforma anterior
