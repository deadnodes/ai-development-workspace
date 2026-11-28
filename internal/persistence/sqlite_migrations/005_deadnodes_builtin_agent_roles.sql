-- Other running processes use this revision to invalidate their state snapshots.
UPDATE control_revision SET revision = revision + 1 WHERE id = 1 AND (
    EXISTS (
        SELECT 1 FROM records
        WHERE kind = 'products' AND id = 'deadnodes'
          AND (json_extract(document, '$.agent_roles.orchestrator_skill') IS NOT 'rcp-orchestrator'
            OR json_extract(document, '$.agent_roles.worker_skill') IS NOT 'rcp-worker')
    )
    OR EXISTS (
        SELECT 1 FROM records
        WHERE kind = 'product_agent_skills' AND product_id = 'deadnodes'
          AND json_extract(document, '$.name') IN ('deadnodes-orchestrator-role', 'deadnodes-worker-role')
    )
);

UPDATE records
SET document = json_set(
    document,
    '$.agent_roles',
    json('{"orchestrator_skill":"rcp-orchestrator","worker_skill":"rcp-worker"}')
)
WHERE kind = 'products' AND id = 'deadnodes';

DELETE FROM records
WHERE kind = 'product_agent_skills'
  AND product_id = 'deadnodes'
  AND json_extract(document, '$.name') IN ('deadnodes-orchestrator-role', 'deadnodes-worker-role');
