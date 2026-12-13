CREATE TABLE orders (amount numeric(12,2), report integer);
CREATE VIEW a_totals AS SELECT sum(amount) AS amount, max(report) AS report FROM orders;
CREATE VIEW report AS SELECT amount FROM a_totals;
CREATE VIEW b_bridge AS SELECT amount FROM a_totals;
CREATE VIEW z_report AS SELECT amount FROM b_bridge;
