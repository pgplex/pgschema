CREATE DOMAIN positive_int AS integer
  CONSTRAINT positive_int_max CHECK (VALUE < 1000000);

CREATE TABLE orders (id integer PRIMARY KEY, quantity positive_int);

INSERT INTO orders VALUES (1, 0);

-- The existing row breaks the new check, so it is added NOT VALID
ALTER DOMAIN positive_int ADD CONSTRAINT positive_int_check CHECK (VALUE > 0) NOT VALID;
