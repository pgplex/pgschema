ALTER TABLE t_type ALTER COLUMN c TYPE double precision USING c::double precision;

UPDATE t_type SET c = 1.1 WHERE id = 1;

UPDATE t_type SET c = NULL WHERE id = 2;

UPDATE t_type SET c = 0.5 WHERE id = 3;
