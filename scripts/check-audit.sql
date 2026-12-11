-- Run in the Agent PostgreSQL database after exercising the workflow.
WITH chain AS (
    SELECT panel_id, array_agg(DISTINCT kind) AS kinds
    FROM audit_events
    WHERE actor <> '' AND occurred_at IS NOT NULL
    GROUP BY panel_id
)
SELECT
    COUNT(*) AS agent_orders_written,
    COUNT(*) FILTER (
        WHERE chain.kinds @> ARRAY[
            'panel_received', 'panel_extracted', 'rules_evaluated',
            'lis_order_queued', 'lis_order_written'
        ]
        AND lis.id IS NOT NULL
        AND lis.patient_id = lab.patient_id
        AND lis.items = lab.items
        AND (r.reviewer IS NULL OR EXISTS (
            SELECT 1 FROM audit_events confirmation
            WHERE confirmation.panel_id = lab.panel_id
              AND confirmation.kind = 'review_completed'
              AND confirmation.actor = r.reviewer
        ))
    ) AS with_complete_chain
FROM orders AS lab
LEFT JOIN chain ON chain.panel_id = lab.panel_id
LEFT JOIN reviews r ON r.panel_id = lab.panel_id
LEFT JOIN mock_lis.orders AS lis ON lis.id = lab.id::text
WHERE lab.state = 'ordered';
