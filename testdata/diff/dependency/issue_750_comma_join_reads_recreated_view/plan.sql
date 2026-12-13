DROP VIEW IF EXISTS a_report RESTRICT;

DROP VIEW IF EXISTS z_totals RESTRICT;

ALTER TABLE orders ALTER COLUMN amount TYPE numeric(12,2);

CREATE OR REPLACE VIEW z_totals AS
 SELECT sum(amount) AS amount,
    1 AS a_report
   FROM orders;

CREATE OR REPLACE VIEW a_report AS
 SELECT o.id,
    o.amount,
    t.amount AS total
   FROM orders o,
    z_totals t;
