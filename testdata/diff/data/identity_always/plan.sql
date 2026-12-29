INSERT INTO color (id, name) OVERRIDING SYSTEM VALUE VALUES (4, 'yellow');

SELECT setval(pg_get_serial_sequence('color', 'id'), greatest(nextval(pg_get_serial_sequence('color', 'id')) - 1, 4)) WHERE coalesce(pg_sequence_last_value(pg_get_serial_sequence('color', 'id')), 0) < 4;

UPDATE color SET name = 'lime' WHERE id = 2;

DELETE FROM color WHERE id = 3;
