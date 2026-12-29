INSERT INTO color (id, name) OVERRIDING SYSTEM VALUE VALUES (4, 'yellow');

SELECT setval(pg_get_serial_sequence('color', 'id'), greatest(n, 4), n <= 4) FROM (SELECT coalesce(pg_sequence_last_value(pg_get_serial_sequence('color', 'id')), nextval(pg_get_serial_sequence('color', 'id'))) AS n WHERE coalesce(pg_sequence_last_value(pg_get_serial_sequence('color', 'id')) < 4, true)) AS s;

UPDATE color SET name = 'lime' WHERE id = 2;

DELETE FROM color WHERE id = 3;
