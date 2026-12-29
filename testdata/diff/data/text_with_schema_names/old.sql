CREATE TABLE note (
    id integer PRIMARY KEY,
    body text NOT NULL,
    meta jsonb
);

INSERT INTO note (id, body, meta) VALUES
    (1, 'see public.country', '{"ref": "public.country"}'),
    (2, 'old text', NULL),
    (3, E'it\'s public.x', '["public.country", "public.note"]'),
    (5, 'drop public.old_table', NULL);
