INSERT INTO note (id, body, meta) VALUES (4, 'SELECT * FROM public.note; -- public.note', '{"sql": "INSERT INTO public.note VALUES (''public.x'')"}');

UPDATE note SET body = 'it''s public.x, not "public"."x"', meta = '{"path": "public.note.body", "table": "public.country"}' WHERE id = 2;

DELETE FROM note WHERE id = 5;
