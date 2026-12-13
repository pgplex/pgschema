CREATE TABLE orders (amount numeric(12,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW b_bridge AS SELECT amount FROM a_totals;
CREATE VIEW report AS SELECT amount, 1 AS extra FROM b_bridge;
CREATE VIEW summary AS SELECT r.extra, b.amount FROM report r CROSS JOIN b_bridge b;
