CREATE TABLE orders (amount numeric(12,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW b_bridge AS SELECT amount FROM a_totals;
CREATE VIEW z_report AS SELECT amount AS total FROM b_bridge;
CREATE VIEW z_report_label AS SELECT total FROM z_report;
COMMENT ON VIEW z_report IS 'report over the bridge';
