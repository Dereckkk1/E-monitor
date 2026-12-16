-- Reversão da 0078. A fotografia é cópia do que o hub calculou: o hub reenvia a
-- da campanha na próxima busca ou marcação, então derrubar a tabela não perde dado.
--
-- lock_timeout: mesma proteção do up — derrubar a FK mexe no lock de `campaigns`.

BEGIN;

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DROP TABLE IF EXISTS hub_failure_snapshots;
DROP TABLE IF EXISTS hub_failure_status;

COMMIT;
