CREATE TABLE audit (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    action text NOT NULL,
    code text NOT NULL
);

CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL
);

CREATE FUNCTION log_country() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        INSERT INTO audit (action, code) VALUES (TG_OP, OLD.code);
    ELSE
        INSERT INTO audit (action, code) VALUES (TG_OP, NEW.code);
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER country_audit AFTER INSERT OR UPDATE OR DELETE ON country
    FOR EACH ROW EXECUTE FUNCTION log_country();

-- The trigger writes a row into audit for each of these, here and when the plan
-- is applied. audit is not under [data] tables, so no row of it is planned or
-- compared: this case does not show that the trigger fired.
INSERT INTO country (code, name) VALUES
    ('FR', 'France'),
    ('IL', 'State of Israel'),
    ('US', 'United States');
