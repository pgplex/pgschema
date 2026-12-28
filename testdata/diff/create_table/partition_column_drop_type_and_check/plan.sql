ALTER TABLE metrics DROP COLUMN legacy;

ALTER TABLE metrics ALTER COLUMN amount DROP DEFAULT;

ALTER TABLE metrics ALTER COLUMN amount TYPE bigint USING amount::bigint;

ALTER TABLE metrics ALTER COLUMN amount SET DEFAULT 1;

ALTER TABLE metrics
ADD CONSTRAINT metrics_id_check CHECK (id >= 0) NOT VALID;

ALTER TABLE metrics VALIDATE CONSTRAINT metrics_id_check;

ALTER TABLE metrics DROP CONSTRAINT metrics_amount_check;

ALTER TABLE metrics
ADD CONSTRAINT metrics_amount_check CHECK (amount >= 1) NOT VALID;

ALTER TABLE metrics VALIDATE CONSTRAINT metrics_amount_check;

ALTER TABLE ONLY a_metrics_low ALTER COLUMN amount SET DEFAULT 5;
