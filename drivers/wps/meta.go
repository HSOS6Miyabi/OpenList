package wps

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Addition struct {
	driver.RootPath
	Cookie   string `json:"cookie" help:"Optional WPS Cookie header. Required when NWAFU credentials are not configured. When NWAFU credentials are set, a missing or expired Cookie is renewed automatically with a full NWAFU SSO login."`
	Mode     string `json:"mode" type:"select" options:"Personal,Business" default:"Personal"`
	CustomUA string `json:"custom_ua"`

	NWAFUUsername   string `json:"nwafu_username" help:"NWAFU campus username (student/staff number). Fill together with nwafu_password and nwafu_totp_secret to enable headless direct NWAFU login and automatic re-login when the WPS Cookie is missing or expires."`
	NWAFUPassword   string `json:"nwafu_password" secret:"true" help:"NWAFU campus password. Used only for the headless official NWAFU SSO login; never sent to WPS."`
	NWAFUTOTPSecret string `json:"nwafu_totp_secret" secret:"true" help:"Base32 RFC 6238 TOTP secret (30 seconds, 6 digits, SHA-1) for the NWAFU security token OTP."`
}

var config = driver.Config{
	Name:        "WPS",
	LocalSort:   true,
	DefaultRoot: "/",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Wps{}
	})
}
