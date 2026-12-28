-- +goose Up

UPDATE scraps
SET created_at = CASE
        WHEN created_at LIKE '% %' THEN REPLACE(created_at, ' ', 'T') || '.000000000Z'
        ELSE created_at
    END,
    updated_at = CASE
        WHEN updated_at LIKE '% %' THEN REPLACE(updated_at, ' ', 'T') || '.000000000Z'
        ELSE updated_at
    END
WHERE created_at LIKE '% %' OR updated_at LIKE '% %';

UPDATE tags
SET created_at = CASE
        WHEN created_at LIKE '% %' THEN REPLACE(created_at, ' ', 'T') || '.000000000Z'
        ELSE created_at
    END,
    updated_at = CASE
        WHEN updated_at LIKE '% %' THEN REPLACE(updated_at, ' ', 'T') || '.000000000Z'
        ELSE updated_at
    END
WHERE created_at LIKE '% %' OR updated_at LIKE '% %';

-- +goose Down
