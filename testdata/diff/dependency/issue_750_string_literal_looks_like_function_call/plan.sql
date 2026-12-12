DROP VIEW IF EXISTS a_totals RESTRICT;

ALTER TABLE orders ALTER COLUMN amount TYPE numeric(12,2);

CREATE OR REPLACE VIEW a_totals AS
 SELECT sum(amount) AS amount
   FROM orders;

CREATE OR REPLACE VIEW b_bridge AS
 SELECT amount
   FROM a_totals;

CREATE OR REPLACE VIEW report AS
 SELECT amount,
    1 AS extra,
    'read_report('::text AS label
   FROM b_bridge;

CREATE OR REPLACE FUNCTION read_report()
RETURNS numeric
LANGUAGE sql
VOLATILE
BEGIN ATOMIC
 SELECT (max(r.extra))::numeric AS max
    FROM public.report r,
     public.a_totals t;
END;

CREATE OR REPLACE VIEW z_final AS
 SELECT read_report() AS amount
   FROM b_bridge;
