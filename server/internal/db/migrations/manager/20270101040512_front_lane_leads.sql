-- A message the front lane hands to a direction lead (#52083) keeps which lead. Such a claim changes once at most: to
-- the main conversation's, when the owner takes the message back before the lead has it. told_by is then the message it
-- went to the main conversation as.
ALTER TABLE assistant_front_lane_claims ADD COLUMN IF NOT EXISTS lead text NOT NULL DEFAULT '';
ALTER TABLE assistant_front_lane_claims DROP CONSTRAINT IF EXISTS assistant_front_lane_claims_lead;
ALTER TABLE assistant_front_lane_claims ADD CONSTRAINT assistant_front_lane_claims_lead CHECK ((claim = 'lead') = (lead <> ''));
