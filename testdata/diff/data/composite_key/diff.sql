INSERT INTO tax_rate (country_code, kind, percent) VALUES ('FR', 'reduced', 5.50);

UPDATE tax_rate SET percent = 15.00 WHERE country_code = 'NZ' AND kind = 'standard';

DELETE FROM tax_rate WHERE country_code = 'NZ' AND kind = 'reduced';
