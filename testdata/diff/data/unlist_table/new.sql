CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE plan_tier (
    id text PRIMARY KEY,
    name text NOT NULL
);

INSERT INTO country (code, name) VALUES ('IL', 'Israel'), ('US', 'United States');

-- plan_tier is no longer under [data] tables: these rows differ from the
-- database, and the plan leaves the rows of the database as they are.
INSERT INTO plan_tier (id, name) VALUES ('enterprise', 'Enterprise'), ('free', 'Free tier');
