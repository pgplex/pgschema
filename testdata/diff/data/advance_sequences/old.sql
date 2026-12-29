CREATE TABLE color (
    id serial PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE untouched (
    id serial PRIMARY KEY,
    name text NOT NULL
);

INSERT INTO color (id, name) VALUES (1, 'red'), (9, 'blue');
INSERT INTO untouched (id, name) VALUES (1, 'before');
