CREATE TYPE dims AS (w integer, h integer, d integer);

CREATE TABLE box (
    id integer PRIMARY KEY,
    size dims,
    sizes dims[]
);

-- The plan changes how every value of the type reads: (1,2) becomes (1,2,).
-- So both columns are written for every row, also for the row that holds NULL
-- before and after.
INSERT INTO box (id, size, sizes) VALUES
    (1, '(1,2,)', '{"(3,4,)"}'),
    (2, NULL, NULL);
