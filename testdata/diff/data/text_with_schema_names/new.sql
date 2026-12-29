CREATE TABLE note (
    id integer PRIMARY KEY,
    body text NOT NULL,
    meta jsonb
);

INSERT INTO public.note (id, body, meta) VALUES
    (1, 'see public.country', '{"ref": "public.country"}'),
    (2, E'it\'s public.x, not "public"."x"', '{"path": "public.note.body", "table": "public.country"}'),
    (3, E'it\'s public.x', '["public.country", "public.note"]'),
    (4, 'SELECT * FROM public.note; -- public.note', '{"sql": "INSERT INTO public.note VALUES (''public.x'')"}');
