CREATE TYPE setting_kind AS ENUM ('flag', 'limit');

CREATE DOMAIN percent AS numeric(5,2) CHECK (VALUE BETWEEN 0 AND 100);

CREATE TABLE setting (
    id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL,
    kind setting_kind NOT NULL,
    ratio numeric(10,2),
    share percent,
    weight double precision,
    seats bigint,
    enabled boolean,
    tags text[],
    payload jsonb,
    valid_from date,
    updated_at timestamptz,
    every interval,
    blob bytea,
    note text,
    upper_name text GENERATED ALWAYS AS (upper(name)) STORED
);

-- Row 1 is the row of the database written another way. Row 2 changes every
-- column but the key, and row 3 is new.
INSERT INTO setting (id, name, kind, ratio, share, weight, seats, enabled, tags, payload, valid_from, updated_at, every, blob, note) OVERRIDING SYSTEM VALUE VALUES
    (1, 'alpha', 'flag', 1.50, 50.00, 5e-1, 10, 't', ARRAY['a', 'b'], '{"k":1}', 'January 1, 2024', '2024-01-01 02:00:00+02', 'P1D', '\x00FF', 'it''s'),
    (2, 'Bêta', 'flag', 2.5, 12.5, -0.25, 9007199254740993, false, '{"x y",NULL,"it''s"}', '{"path": "C:\\temp", "quote": "it''s"}', '2024-02-29', '2024-06-01 12:30:00+02', '90 minutes', '\xdead', 'Côte d''Ivoire \ 日本'),
    (3, 'gamma', 'limit', 2, 100, 1e20, -1, true, '{c}', '{"z": [1, 2]}', '2024-06-01', '2024-06-01 12:30:00+02', '1 month -1 day', '\xbeef', NULL);
