CREATE DOMAIN positive_int AS integer
  NOT NULL
  CONSTRAINT positive_int_max CHECK (VALUE < 1000000);

ALTER DOMAIN positive_int ADD CONSTRAINT positive_int_check CHECK (VALUE > 0) NOT VALID;

ALTER DOMAIN percentage DROP CONSTRAINT percentage_check;

ALTER DOMAIN percentage ADD CONSTRAINT percentage_check CHECK (VALUE <= 100) NOT VALID;

ALTER DOMAIN rating ADD CONSTRAINT rating_check CHECK (VALUE >= 1 AND VALUE <= 5) NOT VALID;

ALTER DOMAIN score VALIDATE CONSTRAINT score_check;
