INSERT INTO setting (id, name, kind, ratio, share, weight, seats, enabled, tags, payload, valid_from, updated_at, every, blob, note) OVERRIDING SYSTEM VALUE VALUES (3, 'gamma', 'limit', 2.00, '100.00', 1e+20, -1, true, '{c}', '{"z": [1, 2]}', '2024-06-01', '2024-06-01 10:30:00+00', '1 mon -1 days', E'\\xbeef', NULL);

SELECT setval(pg_get_serial_sequence('setting', 'id'), greatest(nextval(pg_get_serial_sequence('setting', 'id')) - 1, 3)) WHERE coalesce(pg_sequence_last_value(pg_get_serial_sequence('setting', 'id')), 0) < 3;

UPDATE setting SET name = 'Bêta', kind = 'flag', ratio = 2.50, share = '12.50', weight = -0.25, seats = 9007199254740993, enabled = false, tags = '{"x y",NULL,it''s}', payload = E'{"path": "C:\\\\temp", "quote": "it''s"}', valid_from = '2024-02-29', updated_at = '2024-06-01 10:30:00+00', every = '01:30:00', blob = E'\\xdead', note = E'Côte d''Ivoire \\ 日本' WHERE id = 2;
