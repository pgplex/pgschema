CREATE TABLE orders (amount numeric(10,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW report AS SELECT 0::numeric AS amount;
CREATE VIEW z_final AS SELECT 0::numeric AS amount;
