CREATE TABLE orders (id integer, amount numeric(10,2));
CREATE VIEW z_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW a_report AS SELECT o.id, t.amount FROM orders o, z_totals t;
