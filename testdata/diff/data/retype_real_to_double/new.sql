CREATE TABLE t_type (
    id integer PRIMARY KEY,
    c double precision
);

-- Every row reads the same before and after: 1.1, NULL and 0.5. Changing the
-- type turns the real 1.1 into 1.100000023841858, so the column is written for
-- every row in the plan that changes it.
INSERT INTO t_type (id, c) VALUES (1, 1.1), (2, NULL), (3, 0.5);
