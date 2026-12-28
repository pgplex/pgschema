CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL,
    internal_note text,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plan_tier (
    id text PRIMARY KEY,
    name text NOT NULL,
    internal_note text,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- updated_at is ignored in both tables, and internal_note in country only: the
-- values written for them here are not used.
INSERT INTO country (code, name, internal_note, updated_at) VALUES
    ('FR', 'France', 'not used', '2024-06-01 00:00:00+00'),
    ('IL', 'State of Israel', 'not used', '2024-06-01 00:00:00+00'),
    ('US', 'United States', 'not used', '2024-06-01 00:00:00+00');

INSERT INTO plan_tier (id, name, internal_note, updated_at) VALUES
    ('free', 'Free', 'new note', '2024-06-01 00:00:00+00'),
    ('team', 'Team', 'same note', '2024-06-01 00:00:00+00');
