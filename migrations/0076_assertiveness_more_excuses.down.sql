-- Reversão da 0076. Dado derivado: nada se perde além dos cinco contadores, e o
-- código anterior não os lê.
ALTER TABLE assertiveness_daily
    DROP COLUMN IF EXISTS x_never_matched,
    DROP COLUMN IF EXISTS x_station_silent,
    DROP COLUMN IF EXISTS x_other_material,
    DROP COLUMN IF EXISTS x_not_linked,
    DROP COLUMN IF EXISTS x_live_read;
