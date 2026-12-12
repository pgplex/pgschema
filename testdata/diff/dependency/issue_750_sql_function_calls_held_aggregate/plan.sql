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
    1 AS extra
   FROM b_bridge;

CREATE OR REPLACE FUNCTION add_extra(
    state numeric,
    v numeric
)
RETURNS numeric
LANGUAGE sql
VOLATILE
BEGIN ATOMIC
 SELECT ((add_extra.state + add_extra.v) + (max(r.extra))::numeric)
    FROM public.report r,
     public.a_totals t;
END;

CREATE AGGREGATE sum_extra(numeric) (
    SFUNC = add_extra,
    STYPE = numeric,
    INITCOND = '0'
);

CREATE OR REPLACE FUNCTION total_extra()
RETURNS numeric
LANGUAGE sql
VOLATILE
BEGIN ATOMIC
 SELECT public.sum_extra(t.amount) AS sum_extra
    FROM public.a_totals t;
END;
