CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE plan_tier (
    id text PRIMARY KEY,
    name text NOT NULL
);

INSERT INTO country (code, name) VALUES ('IL', 'Israel'), ('US', 'United States');
INSERT INTO plan_tier (id, name) VALUES ('free', 'Free'), ('legacy', 'Legacy'), ('team', 'Team');
