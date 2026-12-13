CREATE TABLE orders (id integer, amount numeric(12,2));
CREATE VIEW z_totals AS SELECT sum(amount) AS amount, 1 AS a_report FROM orders;
CREATE VIEW a_report AS SELECT o.id, o.amount, t.amount AS total FROM orders o, z_totals t;
