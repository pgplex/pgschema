CREATE TABLE orders (amount numeric(10,2), report integer);
CREATE VIEW a_totals AS SELECT sum(amount) AS amount, max(report) AS report FROM orders;
CREATE VIEW report AS SELECT amount FROM a_totals;
CREATE VIEW z_report AS SELECT 0::numeric AS amount;
