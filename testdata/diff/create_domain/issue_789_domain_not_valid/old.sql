-- Gains a NOT VALID constraint
CREATE DOMAIN rating AS integer;

-- Its NOT VALID constraint is validated
CREATE DOMAIN score AS integer;
ALTER DOMAIN score ADD CONSTRAINT score_check CHECK (VALUE >= 0) NOT VALID;

-- Its validated constraint becomes NOT VALID
CREATE DOMAIN percentage AS integer
  CONSTRAINT percentage_check CHECK (VALUE <= 100);
