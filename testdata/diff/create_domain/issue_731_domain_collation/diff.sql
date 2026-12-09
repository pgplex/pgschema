DROP DOMAIN IF EXISTS short_code RESTRICT;

CREATE DOMAIN short_code AS character varying(8) COLLATE "C"
  DEFAULT 'xx'::character varying
  NOT NULL
  CONSTRAINT short_code_check CHECK (length(VALUE::text) > 1);

COMMENT ON DOMAIN short_code IS 'Short codes for lookup keys.';

REVOKE USAGE ON TYPE short_code FROM PUBLIC;

GRANT USAGE ON TYPE short_code TO app_role;
