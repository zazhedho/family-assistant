package domainactivity

import "time"

const fieldExpiredML = "details.expired_ml"

// MaxFeedingML caps every feeding ml value (volume, leftover, expired).
const MaxFeedingML = 100000

func init() { registerKind("feeding", validateFeeding) }

func validateFeeding(d Details) error {
	volume, hasVolume, err := optInt(d, "volume_ml", 1)
	if err != nil {
		return err
	}
	leftover, hasLeftover, err := optInt(d, "leftover_ml", 0)
	if err != nil {
		return err
	}
	expired, hasExpired, err := optInt(d, "expired_ml", 0)
	if err != nil {
		return err
	}
	if err := validateLeftoverReportedAt(d); err != nil {
		return err
	}
	outcome, err := feedingOutcome(d)
	if err != nil {
		return err
	}
	return checkFeedingAmounts(feedingAmounts{volume, leftover, expired, hasVolume, hasLeftover, hasExpired}, outcome)
}

type feedingAmounts struct {
	volume, leftover, expired          int
	hasVolume, hasLeftover, hasExpired bool
}

func validateLeftoverReportedAt(d Details) error {
	v, ok := d["leftover_reported_at"]
	if !ok {
		return nil
	}
	s, isStr := v.(string)
	if !isStr {
		return detailsErr("details.leftover_reported_at", "must be an RFC3339 timestamp")
	}
	if _, perr := time.Parse(time.RFC3339, s); perr != nil {
		return detailsErr("details.leftover_reported_at", "must be an RFC3339 timestamp")
	}
	return nil
}

func feedingOutcome(d Details) (string, error) {
	v, ok := d["outcome"]
	if !ok {
		return "", nil
	}
	s, isStr := v.(string)
	if !isStr || (s != OutcomeFinished && s != OutcomeExpired) {
		return "", detailsErr("details.outcome", "must be finished or expired")
	}
	return s, nil
}

func checkFeedingAmounts(f feedingAmounts, outcome string) error {
	if f.hasVolume && f.hasLeftover && f.leftover > f.volume {
		return detailsErr("details.leftover_ml", "must not exceed volume_ml")
	}
	if f.hasVolume && f.hasExpired && f.expired > f.volume {
		return detailsErr(fieldExpiredML, "must not exceed volume_ml")
	}
	if f.hasLeftover && f.hasExpired && f.expired > f.leftover {
		return detailsErr(fieldExpiredML, "must not exceed leftover_ml")
	}
	if outcome == OutcomeExpired && !f.hasExpired {
		return detailsErr(fieldExpiredML, "is required when outcome is expired")
	}
	return nil
}
