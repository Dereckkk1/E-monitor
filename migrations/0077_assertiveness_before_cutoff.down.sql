-- Reversão da 0077. Dado derivado: só o contador some, e o código anterior não o lê.
ALTER TABLE assertiveness_daily
    DROP COLUMN IF EXISTS x_before_cutoff;
