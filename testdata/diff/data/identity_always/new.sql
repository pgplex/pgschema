CREATE TABLE color (
    id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL
);

INSERT INTO color (id, name) OVERRIDING SYSTEM VALUE VALUES
    (1, 'red'),
    (2, 'lime'),
    (4, 'yellow');
