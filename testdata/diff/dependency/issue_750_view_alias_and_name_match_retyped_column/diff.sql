DROP VIEW IF EXISTS report RESTRICT;

DROP VIEW IF EXISTS a_totals RESTRICT;

ALTER TABLE orders ALTER COLUMN amount TYPE numeric(12,2);

CREATE OR REPLACE VIEW a_totals AS
 SELECT 1 AS amount,
    max(report) AS report
   FROM orders;

CREATE OR REPLACE VIEW report AS
 SELECT amount
   FROM a_totals;
