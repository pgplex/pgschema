CREATE SEQUENCE IF NOT EXISTS ticket_numbers START WITH 100;

CREATE TABLE IF NOT EXISTS ticket (
    code text,
    number bigint DEFAULT nextval('ticket_numbers'::regclass) NOT NULL,
    CONSTRAINT ticket_pkey PRIMARY KEY (code)
);

INSERT INTO color (id, name) VALUES (4, 'yellow');

SELECT setval('color_id_seq', greatest(nextval('color_id_seq') - 1, 9)) WHERE coalesce(pg_sequence_last_value('color_id_seq'), 0) < 9;

INSERT INTO ticket (code, number) VALUES ('a', 100);

INSERT INTO ticket (code, number) VALUES ('b', 120);

SELECT setval('ticket_numbers', greatest(nextval('ticket_numbers') - 1, 120)) WHERE coalesce(pg_sequence_last_value('ticket_numbers'), 99) < 120;

UPDATE untouched SET name = 'after' WHERE id = 1;
