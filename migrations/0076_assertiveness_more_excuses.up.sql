-- assertiveness_daily ganha cinco baldes de manual DESCULPADA.
--
-- A revisão das 417 falhas de nov/2026 (uma por uma, com a causa provável) mostrou
-- que mais da metade não era o detector errando: era leitura ao vivo, cadastro,
-- outro spot do cliente no ar, stream mudo o dia inteiro ou um material que nunca
-- casou naquela emissora. Contadas como miss, elas puxavam o card pra baixo por
-- coisa que o matcher não tem como pegar. A regra de cada balde está em
-- workers/internal/assertiveness/compute.go (fonte) e scripts/sql/assertividade.sql
-- (verificação); o porquê, em docs/features/assertiveness-metric.md.
--
-- Dado DERIVADO: o scheduler recompõe a janela (dois meses + o corrente) na
-- subida da API, então as linhas antigas ganham os números certos no primeiro
-- tick depois do deploy. O DEFAULT 0 só existe pra o ALTER não reescrever nada.

ALTER TABLE assertiveness_daily
    ADD COLUMN IF NOT EXISTS x_live_read      INT NOT NULL DEFAULT 0,  -- material do tipo "Ao vivo": locução muda a cada leitura
    ADD COLUMN IF NOT EXISTS x_not_linked     INT NOT NULL DEFAULT 0,  -- emissora fora da campanha ou do vínculo do material: o worker nem procurava
    ADD COLUMN IF NOT EXISTS x_other_material INT NOT NULL DEFAULT 0,  -- outro material do cliente detectado na emissora em ±5 min
    ADD COLUMN IF NOT EXISTS x_station_silent INT NOT NULL DEFAULT 0,  -- emissora com sinal, mas sem nenhuma detecção automática no dia (AMBÍGUO)
    ADD COLUMN IF NOT EXISTS x_never_matched  INT NOT NULL DEFAULT 0;  -- material nunca detectado nessa emissora no mês (AMBÍGUO)
