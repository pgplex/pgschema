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

INSERT INTO setting (id, name, kind, ratio, share, weight, seats, enabled, tags, payload, valid_from, updated_at, every, blob, note) OVERRIDING SYSTEM VALUE VALUES
    (1, 'alpha', 'flag', 1.5, 50, 0.5, 10, true, '{a,b}', '{"k": 1}', '2024-01-01', '2024-01-01T00:00:00Z', '1 day', '\x00ff', 'it''s'),
    (2, 'beta', 'limit', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, '');
