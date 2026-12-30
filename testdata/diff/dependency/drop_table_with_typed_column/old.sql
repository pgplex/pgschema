CREATE TABLE point_pair (
    x integer,
    y integer
);

CREATE TABLE shape (
    id integer NOT NULL,
    corner point_pair,
    corners point_pair[]
);

CREATE INDEX shape_corner_idx ON shape (corner);
