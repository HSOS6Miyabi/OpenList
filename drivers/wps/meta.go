package wps

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Addition struct {
	driver.RootPath
	Cookie   string `json:"cookie" help:"Optional WPS Cookie header. Required when neither WPS email/password nor NWAFU credentials are configured. With credentials configured, a missing or expired Cookie is renewed automatically (native WPS email/password login takes precedence over NWAFU SSO when both are set)."`
	Mode     string `json:"mode" type:"select" options:"Personal,Business" default:"Personal"`
	CustomUA string `json:"custom_ua"`

	WPSEmail       string `json:"wps_email" help:"WPS native account email (or phone). Fill together with wps_password to sign in through the official WPS account login and to re-login automatically when the WPS session expires. Native email/password login takes precedence over NWAFU SSO when both are configured."`
	WPSPassword    string `json:"wps_password" secret:"true" help:"WPS native account password. Passed only to the local WPS email login helper through the WPS_PASSWORD environment variable; never logged."`
	WPSEmailHelper string `json:"wps_email_helper" help:"Optional path to the WPS email login helper (wps-email-login-helper.exe or wps-email-login.mjs), or its directory. Defaults to OPENLIST_WPS_EMAIL_HELPER / WPS_EMAIL_HELPER / WPS_EMAIL_HELPER_DIR, then tools/wps-email-login next to the OpenList executable or directly under the working directory (parent directories are not searched). The helper receives WPS_PASSWORD via env, so only auto-discover from a trusted working directory. The helper needs system Chrome/Edge (and Node.js >= 20 only when using the .mjs helper)."`
	WPSEmailHeaded bool   `json:"wps_email_headed" type:"bool" default:"false" help:"Run the WPS email login browser in headed mode. By default the helper runs headless and automatically retries with a visible browser if headless is challenged."`

	NWAFUUsername       string `json:"nwafu_username" help:"NWAFU campus username (student/staff number). Fill together with nwafu_password and nwafu_totp_secret to enable headless direct NWAFU login and automatic re-login when the WPS Cookie is missing or expires."`
	NWAFUPassword       string `json:"nwafu_password" secret:"true" help:"NWAFU campus password. Used only for the headless official NWAFU SSO login; never sent to WPS."`
	NWAFUTOTPSecret     string `json:"nwafu_totp_secret" secret:"true" help:"Base32 RFC 6238 TOTP secret (30 seconds, 6 digits, SHA-1) for the NWAFU security token OTP."`
	NWAFUCaptchaYoloCmd string `json:"nwafu_captcha_yolo_cmd" help:"Optional path to the native NWAFU image-captcha helper (nwafu-captcha-yolo.exe or its .cmd wrapper), or to the directory containing it. Used only when CAS asks for the legacy 4-character image captcha (captchaSwitch=1); the default slider flow needs no external helper. Defaults to NWAFU_CAPTCHA_YOLO_CMD / OPENLIST_NWAFU_YOLO, then tools/captcha-yolo/bin beside the OpenList executable or under the working directory. The bundled native helper uses ONNX Runtime and needs no Python; NWAFU_CAPTCHA_YOLO_PROVIDER selects auto|cpu|dml|cuda. Each login runs the helper once in a short-lived process so model RAM is released on exit. Set NWAFU_CAPTCHA_IMAGE=off to disable image-captcha solving."`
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
