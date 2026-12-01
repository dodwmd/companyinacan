package config

import "fmt"

// IdentityNone is the default identity setting of board and entity: sign-ins are not linked to the
// people directory (specs/077-board-directory-link). The other value is IdentityDirectory.
const IdentityNone = "none"

// BoardModules are the two modules of the can-board binary, each with its own identity setting.
var BoardModules = []string{"board", "entity"}

// ReadBoardIdentity reads modules.board.settings.identity or modules.entity.settings.identity. As
// with equity's, a value that is not understood is an error, never the default.
func ReadBoardIdentity(settings map[string]any) (string, error) {
	switch v := settings[SettingIdentity]; v {
	case nil, "", IdentityNone:
		return IdentityNone, nil
	case IdentityDirectory:
		return IdentityDirectory, nil
	default:
		return IdentityNone, fmt.Errorf("%s must be %s or %s (got %v)", SettingIdentity, IdentityNone, IdentityDirectory, v)
	}
}
