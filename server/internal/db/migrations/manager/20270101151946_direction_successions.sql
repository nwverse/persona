-- A direction keeps its id when another conversation takes it over. Each row is
-- one takeover: the seat that began, the one it continues, and the direction
-- both are terms of. A seat without a row is named from the seats before it
-- (supervisionstore.Identities), so an older manager's seats need nothing here.
-- A seat is continued at most once, so a direction never has two leads.
-- No manager writes a row before OKR, usage, settings and tasks are stored by
-- the direction's id (#52733, steps 2 to 4). A takeover recorded earlier would
-- hide what the new lead stores under its own id until then.
CREATE TABLE IF NOT EXISTS assistant_direction_successions (
    seat_id bigint PRIMARY KEY REFERENCES assistant_supervisors(seat_id),
    from_seat_id bigint NOT NULL UNIQUE REFERENCES assistant_supervisors(seat_id),
    direction_id text NOT NULL CHECK (btrim(direction_id) <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (seat_id > from_seat_id)
);
