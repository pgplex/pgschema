ALTER TABLE items ADD COLUMN kind "char" DEFAULT 'a'::"char" NOT NULL;

ALTER TABLE items ADD COLUMN flags "char"[];

ALTER TABLE items ADD COLUMN code character(1);

ALTER TABLE items ADD COLUMN thousands numeric(5,-3);

ALTER TABLE items ADD COLUMN ratio numeric(3,5);
