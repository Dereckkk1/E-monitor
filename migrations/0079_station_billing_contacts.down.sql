-- Reversão da 0079. ATENÇÃO: apaga os contatos digitados na tela — a carga da
-- planilha se refaz pelo comando, a edição da tela não.

BEGIN;

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

DROP TABLE IF EXISTS station_billing_contacts;

COMMIT;
