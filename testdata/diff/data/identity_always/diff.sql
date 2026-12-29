INSERT INTO color (id, name) OVERRIDING SYSTEM VALUE VALUES (4, 'yellow');

UPDATE color SET name = 'lime' WHERE id = 2;

DELETE FROM color WHERE id = 3;
