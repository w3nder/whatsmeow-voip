package signaling

import "errors"

type PrimaryDeviceIdentityPolicy uint8

const (
	PrimaryIdentityOmit PrimaryDeviceIdentityPolicy = iota
	PrimaryIdentityAttachWhenAvailable
)

type SenderRoleKind uint8

const (
	SenderRoleCompanion SenderRoleKind = iota
	SenderRoleMobilePrimary
	SenderRoleUnknown
)

type SenderIdentityRole struct {
	Kind   SenderRoleKind
	Policy PrimaryDeviceIdentityPolicy
}

func CompanionRole() SenderIdentityRole {
	return SenderIdentityRole{Kind: SenderRoleCompanion}
}

func MobilePrimaryRole(policy PrimaryDeviceIdentityPolicy) SenderIdentityRole {
	return SenderIdentityRole{Kind: SenderRoleMobilePrimary, Policy: policy}
}

func UnknownRole() SenderIdentityRole {
	return SenderIdentityRole{Kind: SenderRoleUnknown}
}

var (
	ErrUnknownSenderRole = errors.New("unknown sending identity role")
	ErrMissingADVAccount = errors.New("pkmsg requires <device-identity> but no ADV account is present")
)

func (r SenderIdentityRole) Validate() error {
	if r.Kind == SenderRoleUnknown {
		return ErrUnknownSenderRole
	}
	return nil
}

func (r SenderIdentityRole) RequiresAccount() bool {
	return r.Kind == SenderRoleCompanion
}

func (r SenderIdentityRole) omitsPrimaryIdentity() bool {
	return r.Kind == SenderRoleMobilePrimary && r.Policy == PrimaryIdentityOmit
}
