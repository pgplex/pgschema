DROP VIEW IF EXISTS report RESTRICT;

DROP VIEW IF EXISTS a_totals RESTRICT;

ALTER TABLE orders ALTER COLUMN amount TYPE numeric(12,2);

CREATE OR REPLACE VIEW a_totals AS
 SELECT sum(amount) AS amount,
    max(report) AS report
   FROM orders;

CREATE OR REPLACE VIEW report AS
 SELECT amount
   FROM a_totals;

CREATE OR REPLACE VIEW b_bridge AS
 SELECT amount
   FROM a_totals;

CREATE OR REPLACE VIEW z_report AS
 SELECT amount
   FROM b_bridge;
