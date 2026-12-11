CREATE TABLE orders (amount numeric(10,2), x integer, y integer);
CREATE VIEW x AS SELECT amount, y FROM orders;
CREATE VIEW y AS SELECT amount, x FROM orders;
