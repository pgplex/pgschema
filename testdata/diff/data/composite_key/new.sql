CREATE TABLE tax_rate (
    country_code text NOT NULL,
    kind text NOT NULL,
    percent numeric(5,2) NOT NULL,
    PRIMARY KEY (country_code, kind)
);

INSERT INTO tax_rate (country_code, kind, percent) VALUES
    ('FR', 'reduced', 5.5),
    ('FR', 'standard', 20),
    ('NZ', 'standard', 15);
