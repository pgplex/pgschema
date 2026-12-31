-- A new domain with a NOT VALID constraint: NOT VALID is accepted only by
-- ALTER DOMAIN ... ADD CONSTRAINT, not inside CREATE DOMAIN (issue #789)
CREATE DOMAIN positive_int AS integer
  NOT NULL
  CONSTRAINT positive_int_max CHECK (VALUE < 1000000);
ALTER DOMAIN positive_int ADD CONSTRAINT positive_int_check CHECK (VALUE > 0) NOT VALID;

-- Gains a NOT VALID constraint
CREATE DOMAIN rating AS integer;
ALTER DOMAIN rating ADD CONSTRAINT rating_check CHECK (VALUE BETWEEN 1 AND 5) NOT VALID;

-- Its NOT VALID constraint is validated
CREATE DOMAIN score AS integer
  CONSTRAINT score_check CHECK (VALUE >= 0);

-- Its validated constraint becomes NOT VALID
CREATE DOMAIN percentage AS integer;
ALTER DOMAIN percentage ADD CONSTRAINT percentage_check CHECK (VALUE <= 100) NOT VALID;
