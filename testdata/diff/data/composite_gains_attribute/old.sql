CREATE TYPE dims AS (w integer, h integer);

CREATE TABLE box (
    id integer PRIMARY KEY,
    size dims,
    sizes dims[]
);

INSERT INTO box (id, size, sizes) VALUES
    (1, '(1,2)', '{"(3,4)"}'),
    (2, NULL, NULL);
