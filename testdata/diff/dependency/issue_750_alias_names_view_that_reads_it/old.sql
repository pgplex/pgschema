CREATE TABLE orders (amount numeric(10,2));
CREATE VIEW z_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW a_report AS SELECT amount FROM z_totals;
