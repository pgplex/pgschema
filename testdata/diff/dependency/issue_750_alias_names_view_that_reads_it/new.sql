CREATE TABLE orders (amount numeric(12,2));
CREATE VIEW z_totals AS SELECT sum(amount) AS amount, 1 AS a_report FROM orders;
CREATE VIEW a_report AS SELECT amount AS total FROM z_totals;
