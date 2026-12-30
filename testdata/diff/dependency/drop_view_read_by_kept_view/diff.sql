DROP VIEW IF EXISTS account_ids RESTRICT;

DROP MATERIALIZED VIEW IF EXISTS account_count RESTRICT;

DROP VIEW IF EXISTS account_base CASCADE;

CREATE MATERIALIZED VIEW IF NOT EXISTS account_count AS
 SELECT count(*) AS n
   FROM account;

CREATE OR REPLACE VIEW account_ids AS
 SELECT id
   FROM account;

CREATE OR REPLACE VIEW account_first AS
 SELECT min(id) AS id
   FROM account_ids;

GRANT SELECT ON TABLE account_ids TO cascade_reader;
