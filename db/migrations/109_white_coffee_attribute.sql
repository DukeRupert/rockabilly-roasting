-- +goose Up
--
-- is-white-coffee: a tick box beside is-decaf that puts the WHITE COFFEE stamp
-- on a coffee everywhere it is sold. White coffee is a very light roast, not
-- coffee with milk, and customers were buying Rev It Up without knowing it is
-- one.
--
-- The key joins whichever attribute set already holds is-decaf (production's
-- Coffee Profile set was made in admin, so its id is not known here). A
-- database with no such set gets nothing, and staff can add the key by hand.
INSERT INTO attribute_keys (attribute_set_id, name, slug, value_type, position, filterable)
SELECT attribute_set_id, 'Is White Coffee', 'is-white-coffee', 'boolean', position, false
FROM attribute_keys
WHERE slug = 'is-decaf'
ON CONFLICT (attribute_set_id, slug) DO NOTHING;

-- Rev It Up is the shop's white coffee.
INSERT INTO product_attribute_values (product_id, attribute_key_id, value)
SELECT p.id, k.id, 'true'
FROM products p
JOIN product_attribute_sets s ON s.product_id = p.id
JOIN attribute_keys k ON k.attribute_set_id = s.attribute_set_id AND k.slug = 'is-white-coffee'
WHERE p.slug = 'rev-it-up'
ON CONFLICT (product_id, attribute_key_id) DO UPDATE SET value = 'true';

-- +goose Down
DELETE FROM attribute_keys WHERE slug = 'is-white-coffee';
