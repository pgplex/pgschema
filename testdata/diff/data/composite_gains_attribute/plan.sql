ALTER TYPE dims ADD ATTRIBUTE d integer;

UPDATE box SET size = '(1,2,)', sizes = '{"(3,4,)"}' WHERE id = 1;

UPDATE box SET size = NULL, sizes = NULL WHERE id = 2;
