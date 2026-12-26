DROP STATISTICS IF EXISTS places_city;

CREATE STATISTICS IF NOT EXISTS places_builtin ON id, lower(zip) FROM places;

CREATE STATISTICS IF NOT EXISTS places_city ON zip, public.lower(city) FROM places;

CREATE STATISTICS IF NOT EXISTS places_zip ON city, public.lower(zip) FROM places;
