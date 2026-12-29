CREATE SEQUENCE IF NOT EXISTS ticket_numbers START WITH 100;

CREATE TABLE IF NOT EXISTS ticket (
    code text,
    number bigint DEFAULT nextval('ticket_numbers'::regclass) NOT NULL,
    CONSTRAINT ticket_pkey PRIMARY KEY (code)
);

INSERT INTO color (id, name) VALUES (4, 'yellow');

SELECT setval('color_id_seq', greatest(n, 9), n <= 9) FROM (SELECT coalesce(pg_sequence_last_value('color_id_seq'), nextval('color_id_seq')) AS n WHERE coalesce(pg_sequence_last_value('color_id_seq') < 9, true)) AS s;

INSERT INTO ticket (code, number) VALUES ('a', 100);

INSERT INTO ticket (code, number) VALUES ('b', 120);

SELECT setval('ticket_numbers', greatest(n, 120), n <= 120) FROM (SELECT coalesce(pg_sequence_last_value('ticket_numbers'), nextval('ticket_numbers')) AS n WHERE coalesce(pg_sequence_last_value('ticket_numbers') < 120, true)) AS s;

UPDATE untouched SET name = 'after' WHERE id = 1;
