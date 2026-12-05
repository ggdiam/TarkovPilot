package config

// DevHost is set by build.ps1 -Dev through linker flags; release builds leave it empty.
var DevHost string

func IsDev() bool { return DevHost != "" }

func AppName() string {
	if IsDev() {
		return "TarkovPilot-dev"
	}
	return "TarkovPilot"
}

func WebsiteURL(host string) string {
	if IsDev() {
		return "http://" + DevHost
	}
	return "https://" + host
}
