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

CREATE OR REPLACE VIEW summary AS
 SELECT r.extra,
    b.amount
   FROM report r
     CROSS JOIN b_bridge b;
