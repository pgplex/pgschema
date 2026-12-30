CREATE TABLE account (
    id integer NOT NULL,
    name text
);

DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'cascade_reader') THEN
        CREATE ROLE cascade_reader;
    END IF;
END $$;

CREATE VIEW account_base AS
 SELECT id
   FROM account;

CREATE VIEW account_ids AS
 SELECT id
   FROM account_base;

GRANT SELECT ON account_ids TO cascade_reader;

CREATE MATERIALIZED VIEW account_count AS
 SELECT count(*) AS n
   FROM account_base;
