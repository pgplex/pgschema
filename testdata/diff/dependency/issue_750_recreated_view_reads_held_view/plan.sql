DROP VIEW IF EXISTS a_totals RESTRICT;

ALTER TABLE orders ALTER COLUMN amount TYPE numeric(12,2);

CREATE OR REPLACE VIEW a_totals AS
 SELECT sum(amount) AS amount
   FROM orders;

DROP VIEW IF EXISTS z_report_label RESTRICT;

DROP VIEW IF EXISTS z_report RESTRICT;

CREATE OR REPLACE VIEW b_bridge AS
 SELECT amount
   FROM a_totals;

CREATE OR REPLACE VIEW z_report AS
 SELECT amount AS total
   FROM b_bridge;

COMMENT ON VIEW z_report IS 'report over the bridge';

CREATE OR REPLACE VIEW z_report_label AS
 SELECT total
   FROM z_report;
