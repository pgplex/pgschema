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

INSERT INTO country (code, name, internal_note, updated_at) VALUES
    ('IL', 'Israel', 'set by support', '2020-01-01 00:00:00+00'),
    ('US', 'United States', 'set by support', '2020-01-01 00:00:00+00'),
    ('XX', 'Neutral Zone', NULL, '2020-01-01 00:00:00+00');

INSERT INTO plan_tier (id, name, internal_note, updated_at) VALUES
    ('free', 'Free', 'old note', '2020-01-01 00:00:00+00'),
    ('team', 'Team', 'same note', '2020-01-01 00:00:00+00');
