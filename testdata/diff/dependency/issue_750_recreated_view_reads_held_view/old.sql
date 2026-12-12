CREATE TABLE orders (amount numeric(10,2));
CREATE VIEW a_totals AS SELECT sum(amount) AS amount FROM orders;
CREATE VIEW z_report AS SELECT 0::numeric AS amount;
CREATE VIEW z_report_label AS SELECT amount FROM z_report;
COMMENT ON VIEW z_report IS 'report over the bridge';
