package sync

import "github.com/lthiagol/seagull/internal/model"

// RedactImageInfo masks credentials in image metadata for display:
// Entrypoint, Cmd and Command with the argv cut-off (displayArgv's rules, per item),
// label values cut like one argv token, and masked whole when the label key
// holds a secret word. EnvNames are names only and pass through.
func RedactImageInfo(info model.ImageInfo) model.ImageInfo {
	info.Entrypoint = RedactArgv(info.Entrypoint)
	info.Cmd = RedactArgv(info.Cmd)
	info.Command = RedactArgv(info.Command)
	if info.Labels != nil {
		labels := make(map[string]string, len(info.Labels))
		for k, v := range info.Labels {
			if v != "" && hasSecretWord(asciiLower(k)) {
				v = maskedValue
			} else {
				v, _ = redactArgvToken(v)
			}
			labels[k] = v
		}
		info.Labels = labels
	}
	return info
}
