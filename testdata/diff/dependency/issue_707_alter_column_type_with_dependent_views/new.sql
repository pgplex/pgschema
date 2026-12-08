CREATE TABLE orders (
    id bigserial PRIMARY KEY,
    total numeric(12,2) NOT NULL,
    note varchar(100)
);

CREATE TABLE customers (
    id bigint PRIMARY KEY,
    name text
);

CREATE VIEW order_totals AS SELECT sum(total) AS total FROM orders;

COMMENT ON VIEW order_totals IS 'sum of all orders';

GRANT SELECT ON order_totals TO PUBLIC;

CREATE VIEW order_notes AS SELECT o.id, o.note, c.name FROM orders o JOIN customers c ON c.id = o.id;

CREATE VIEW order_notes_upper AS SELECT id, upper(note) AS note FROM order_notes;

CREATE MATERIALIZED VIEW order_totals_mv AS SELECT sum(total) AS total FROM orders;

CREATE VIEW order_totals_mv_report AS SELECT total FROM order_totals_mv;

CREATE VIEW order_totals_label AS SELECT 0::numeric AS total;

CREATE VIEW order_totals_summary AS SELECT total FROM order_totals;

GRANT SELECT ON order_totals_label TO PUBLIC;

CREATE VIEW order_ranked_floor AS SELECT 0::numeric AS total;

CREATE VIEW order_ranked AS SELECT o.total FROM orders o CROSS JOIN order_ranked_floor;

CREATE MATERIALIZED VIEW order_max_mv AS SELECT max(total) AS total FROM orders;

CREATE TABLE invoices (
    id bigint,
    amount numeric(12,2)
);

CREATE TABLE invoice_lines (
    note text
) INHERITS (invoices);

CREATE VIEW invoice_line_amounts AS SELECT amount FROM invoice_lines;

CREATE VIEW customer_ids AS SELECT 0::bigint AS id;

CREATE VIEW customer_names AS SELECT c.name FROM customers c CROSS JOIN customer_ids;

CREATE MATERIALIZED VIEW customer_count_mv AS SELECT count(name) AS n FROM customers;

CREATE VIEW customer_count AS SELECT 0::bigint AS n;
