-- Keep the original checkpoint row writable by older managers. Additional sessions
-- on the same to-do have their own rows, keyed by the same identity used for dispatch.
CREATE TABLE todo_recovery_session_state (
    LIKE todo_recovery_state INCLUDING DEFAULTS INCLUDING CONSTRAINTS,
    PRIMARY KEY (todo_id, machine_id, session_id),
    FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
);

CREATE VIEW todo_recovery_checkpoints AS
    SELECT * FROM todo_recovery_state
    UNION ALL
    SELECT s.* FROM todo_recovery_session_state s
    WHERE NOT EXISTS (
        SELECT 1 FROM todo_recovery_state l
        WHERE (l.todo_id, l.machine_id, l.session_id) = (s.todo_id, s.machine_id, s.session_id)
    );
