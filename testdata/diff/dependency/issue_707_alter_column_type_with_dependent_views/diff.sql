DROP VIEW IF EXISTS order_totals_label RESTRICT;

DROP VIEW IF EXISTS order_totals RESTRICT;

DROP VIEW IF EXISTS order_ranked_floor RESTRICT;

DROP VIEW IF EXISTS order_ranked RESTRICT;

DROP VIEW IF EXISTS order_notes_upper RESTRICT;

DROP VIEW IF EXISTS order_notes RESTRICT;

DROP VIEW IF EXISTS invoice_line_amounts RESTRICT;

DROP VIEW IF EXISTS order_max_report RESTRICT;

DROP MATERIALIZED VIEW order_max_mv RESTRICT;

DROP VIEW IF EXISTS order_totals_mv_report RESTRICT;

DROP MATERIALIZED VIEW order_totals_mv RESTRICT;

ALTER TABLE invoices ALTER COLUMN amount TYPE numeric(12,2);

ALTER TABLE orders ALTER COLUMN total TYPE numeric(12,2);

ALTER TABLE orders ALTER COLUMN note TYPE varchar(100);

DROP VIEW IF EXISTS customer_ids RESTRICT;

DROP VIEW IF EXISTS customer_names RESTRICT;

DROP VIEW IF EXISTS customer_count RESTRICT;

DROP MATERIALIZED VIEW IF EXISTS customer_count_mv RESTRICT;

CREATE OR REPLACE VIEW customer_count AS
 SELECT 0::bigint AS n;

CREATE MATERIALIZED VIEW IF NOT EXISTS customer_count_mv AS
 SELECT count(name) AS n
   FROM customers;

CREATE OR REPLACE VIEW customer_ids AS
 SELECT 0::bigint AS id;

CREATE OR REPLACE VIEW invoice_line_amounts AS
 SELECT amount
   FROM invoice_lines;

CREATE MATERIALIZED VIEW IF NOT EXISTS order_max_mv AS
 SELECT max(total) AS total
   FROM orders;

CREATE OR REPLACE VIEW order_notes AS
 SELECT o.id,
    o.note,
    c.name
   FROM orders o
     JOIN customers c ON c.id = o.id;

CREATE OR REPLACE VIEW order_ranked_floor AS
 SELECT 0::numeric AS total;

CREATE OR REPLACE VIEW order_totals AS
 SELECT sum(total) AS total
   FROM orders;

COMMENT ON VIEW order_totals IS 'sum of all orders';

CREATE OR REPLACE VIEW order_totals_label AS
 SELECT 0::numeric AS total;

CREATE MATERIALIZED VIEW IF NOT EXISTS order_totals_mv AS
 SELECT sum(total) AS total
   FROM orders;

CREATE OR REPLACE VIEW customer_names AS
 SELECT c.name
   FROM customers c
     CROSS JOIN customer_ids;

CREATE OR REPLACE VIEW order_notes_upper AS
 SELECT id,
    upper(note::text) AS note
   FROM order_notes;

CREATE OR REPLACE VIEW order_ranked AS
 SELECT o.total
   FROM orders o
     CROSS JOIN order_ranked_floor;

CREATE OR REPLACE VIEW order_totals_mv_report AS
 SELECT total
   FROM order_totals_mv;

CREATE OR REPLACE VIEW order_totals_summary AS
 SELECT total
   FROM order_totals;

GRANT SELECT ON TABLE order_totals TO PUBLIC;

GRANT SELECT ON TABLE order_totals_label TO PUBLIC;
