CREATE TABLE orders (amount numeric(12,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW b_bridge AS SELECT amount FROM a_totals;
CREATE VIEW z_report AS SELECT amount FROM b_bridge;
