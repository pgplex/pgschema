CREATE TABLE tax_rate (
    country_code text NOT NULL,
    kind text NOT NULL,
    percent numeric(5,2) NOT NULL,
    PRIMARY KEY (country_code, kind)
);

INSERT INTO tax_rate (country_code, kind, percent) VALUES
    ('FR', 'standard', 20.00),
    ('NZ', 'reduced', 0),
    ('NZ', 'standard', 12.50);
