CREATE TABLE tag (
    id integer PRIMARY KEY,
    name text NOT NULL,
    slug text NOT NULL
);

CREATE FUNCTION set_slug() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.slug := lower(NEW.name);
    RETURN NEW;
END;
$$;

CREATE TRIGGER tag_slug BEFORE INSERT OR UPDATE ON tag
    FOR EACH ROW EXECUTE FUNCTION set_slug();

INSERT INTO tag (id, name, slug) VALUES
    (1, 'Alpha', 'alpha'),
    (2, 'Beta', 'beta'),
    (4, 'Delta', 'delta');
