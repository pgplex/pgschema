CREATE SEQUENCE ticket_numbers START WITH 100;

CREATE TABLE color (
    id serial PRIMARY KEY,
    name text NOT NULL
);

-- An UPDATE that does not write the serial column moves no sequence.
CREATE TABLE untouched (
    id serial PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE ticket (
    code text PRIMARY KEY,
    number bigint NOT NULL DEFAULT nextval('ticket_numbers')
);

-- The sequence moves past 9, a row that is there already.
INSERT INTO color (id, name) VALUES (1, 'red'), (4, 'yellow'), (9, 'blue');
INSERT INTO untouched (id, name) VALUES (1, 'after');
INSERT INTO ticket (code, number) VALUES ('a', 100), ('b', 120);
