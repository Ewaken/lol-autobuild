package domain

type RunePage struct {
	PrimaryStyleID  int
	SubStyleID      int
	SelectedPerkIDs []int
}

const (
	RuneStylePrecision   = 8000
	RuneStyleDomination  = 8100
	RuneStyleSorcery     = 8200
	RuneStyleInspiration = 8300
	RuneStyleResolve     = 8400
)

func IsStyle(styleID int) bool {
	switch styleID {
	case RuneStylePrecision, RuneStyleDomination, RuneStyleSorcery, RuneStyleInspiration, RuneStyleResolve:
		return true
	}

	return false
}

func RuneStyleForKeystone(keystoneID int) (int, bool) {
	switch keystoneID {
	case RuneKeystonePressTheAttack, RuneKeystoneLethalTempo, RuneKeystoneFleetFootwork, RuneKeystoneConqueror:
		return RuneStylePrecision, true
	case RuneKeystoneElectrocute, RuneKeystoneDarkHarvest, RuneKeystoneHailOfBlades:
		return RuneStyleDomination, true
	case RuneKeystoneSummonAery, RuneKeystoneArcaneComet, RuneKeystoneStormraidersSurge, RuneKeystoneDeathfireTouch:
		return RuneStyleSorcery, true
	case RuneKeystoneGraspOfTheUndying, RuneKeystoneAftershock, RuneKeystoneGuardian:
		return RuneStyleResolve, true
	case RuneKeystoneGlacialAugment, RuneKeystoneUnsealedSpellbook, RuneKeystoneFirstStrike:
		return RuneStyleInspiration, true
	default:
		return 0, false
	}
}

const (
	RuneKeystonePressTheAttack    = 8005
	RuneKeystoneLethalTempo       = 8008
	RuneKeystoneFleetFootwork     = 8021
	RuneKeystoneConqueror         = 8010
	RuneKeystoneElectrocute       = 8112
	RuneKeystoneDarkHarvest       = 8128
	RuneKeystoneHailOfBlades      = 9923
	RuneKeystoneSummonAery        = 8214
	RuneKeystoneArcaneComet       = 8229
	RuneKeystoneStormraidersSurge = 8230
	RuneKeystoneDeathfireTouch    = 8992
	RuneKeystoneGraspOfTheUndying = 8437
	RuneKeystoneAftershock        = 8439
	RuneKeystoneGuardian          = 8465
	RuneKeystoneGlacialAugment    = 8351
	RuneKeystoneUnsealedSpellbook = 8360
	RuneKeystoneFirstStrike       = 8369
)
