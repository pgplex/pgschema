DROP DOMAIN IF EXISTS short_code RESTRICT;

CREATE DOMAIN short_code AS character varying(8) COLLATE "C"
  DEFAULT 'xx'::character varying
  NOT NULL
  CONSTRAINT short_code_check CHECK (length(VALUE::text) > 1);
