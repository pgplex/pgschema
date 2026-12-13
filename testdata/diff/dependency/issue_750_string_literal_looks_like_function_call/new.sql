CREATE TABLE orders (amount numeric(12,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW b_bridge AS SELECT amount FROM a_totals;
CREATE VIEW report AS SELECT amount, 1 AS extra, 'read_report('::text AS label FROM b_bridge;
CREATE FUNCTION read_report() RETURNS numeric
LANGUAGE sql
BEGIN ATOMIC
  SELECT max(r.extra)::numeric FROM report r, a_totals t;
END;
CREATE VIEW z_final AS SELECT read_report() AS amount FROM b_bridge;
