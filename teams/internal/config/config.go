// Package config holds teamsctl's paths and wire constants.
//
// Every constant lifted from the teams-cli fork (integration branch,
// e08b507) is labeled with its source file; do not "fix" them — they are
// proven wire shapes, not stylistic choices.
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TokenStoreFile is the file name of the token store inside StateDir.
// The on-disk SHAPE mirrors ~/.teams-cli/tokens.json from teams-cli
// ({"ic3":{"secret","expires_on"},...,"region":"amer"}) so the phase-2
// shadow can share state with the live fork if pointed at the same dir
// via --state-dir.
const TokenStoreFile = "tokens.json"

// ChatIndexFile mirrors ~/.teams-cli/last_chats.json (an array of
// short_id/name/type/preview/time/id objects) — same shape, same key
// names.
const ChatIndexFile = "last_chats.json"

// BrowserProfileDir is the Chrome profile dir name inside StateDir.
const BrowserProfileDir = "browser-profile"

// TeamsURL is the Teams web app the login/harvest lane drives.
const TeamsURL = "https://teams.cloud.microsoft/"

// TokenAudiences maps the token-store keys to the MSAL audience URLs the
// harvest scans localStorage for (fork src/config.ts TOKEN_AUDIENCES).
var TokenAudiences = map[string]string{
	"ic3":      "ic3.teams.office.com",
	"search":   "outlook.office.com/search",
	"presence": "presence.teams.microsoft.com",
}

// RegionKeyPattern is the localStorage key fragment whose GTM payload
// carries the AMS region (fork src/config.ts REGION_KEY_PATTERN).
const RegionKeyPattern = "DISCOVER-REGION-GTM"

// ClientInfo is the chatsvc `clientinfo` header the fork's bundle sends
// (fork src/config.ts CLIENT_INFO). Lifted verbatim — including the odd
// Pacific/Auckland offset; it is the proven shape.
const ClientInfo = "os=mac; osVer=10.15.7; proc=x86; lcid=en-us; " +
	"deviceType=1; country=us; clientName=skypeteams; " +
	"clientVer=1415/26031223020; utcOffset=+12:00; timezone=Pacific/Auckland"

// WorkerClientInfo is the clientinfo variant the web worker rides on the
// DELETE / react-PUT / AMS lanes (fork src/api.ts deleteMessage +
// setReaction + AMS_CLIENTINFO). Verbatim.
const WorkerClientInfo = "os=mac; osVer=10.15.7; proc=x86; lcid=en-us; " +
	"deviceType=1; country=us; clientName=skypeteams; " +
	"clientVer=1415/26100212011; utcOffset=+04:00; timezone=Asia/Dubai"

// AMSUserAgent is the User-Agent the AMS (voice media) service gates on
// (fork src/api.ts AMS_UA): non-skypeteams UAs get 400 "platform id".
const AMSUserAgent = "skypeteams/1415/26100212011"

// AMSBase is the Teams async media service the voice-note chain rides.
// eu-prod is the target tenant's region host (fork src/api.ts AMS_BASE).
const AMSBase = "https://eu-prod.asyncgw.teams.microsoft.com/v1"

// ChatsvcBaseURL builds the chatsvc users/ME base for a region.
func ChatsvcBaseURL(region string) string {
	return "https://teams.cloud.microsoft/api/chatsvc/" + region + "/v1/users/ME"
}

// ThreadsBase rewrites a users/ME chatsvc base to the threads base
// (fork api.ts getThreadMembers/createDmThread: strings.replace of
// "/users/ME").
func ThreadsBase(chatsvcBase string) string {
	return strings.ReplaceAll(chatsvcBase, "/users/ME", "")
}

// SearchBase is the substrate host the people-search API rides on.
const SearchBase = "https://substrate.office.com"

// DefaultRegion when tokens.json carries none (fork auth.ts getRegion).
const DefaultRegion = "amer"

// DefaultCDPPort is the remote-debugging port the harvest Chrome lane
// uses. 9341 matches the proven real-Chrome CDP lane.
const DefaultCDPPort = 9341

// Defaults for page sizes (fork src/config.ts).
const (
	DefaultChatPageSize      = 30
	DefaultMessagePageSize   = 20
	DefaultTranscriptFormat  = "vtt"
	DefaultVoiceNoteDuration = 6
	DefaultWatchIntervalSecs = 3
)

// State holds the resolved runtime paths.
type State struct {
	// Dir is the state directory (tokens, chat index, browser profile).
	Dir string

	// profileOverride, when set, replaces the built-in browser-profile
	// path (e.g. pointing at the fork's profile for a phase-2 shadow
	// harvest — operator-gated, never the default).
	profileOverride string
}

// SetBrowserProfileOverride pins the Chrome profile directory.
func (s *State) SetBrowserProfileOverride(p string) { s.profileOverride = p }

// ResolveState determines the state dir:
//
//  1. --state-dir flag (already stripped from args by the CLI)
//  2. TEAMSCTL_STATE_DIR env var
//  3. $HOME/.config/teamsctl (default — deliberately NOT ~/.teams-cli;
//     the live fork's runtime state must never be touched by teamsctl
//     unless the operator explicitly points it there)
func ResolveState(flagDir string) *State {
	dir := flagDir
	if dir == "" {
		dir = os.Getenv("TEAMSCTL_STATE_DIR")
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		dir = filepath.Join(home, ".config", "teamsctl")
	}
	return &State{Dir: dir}
}

// TokenPath is the tokens.json location inside the state dir.
func (s *State) TokenPath() string { return filepath.Join(s.Dir, TokenStoreFile) }

// ChatIndexPath is the last_chats.json location inside the state dir.
func (s *State) ChatIndexPath() string {
	return filepath.Join(s.Dir, ChatIndexFile)
}

// BrowserProfilePath is the Chrome user-data-dir for the CDP lanes.
func (s *State) BrowserProfilePath() string {
	if s.profileOverride != "" {
		return s.profileOverride
	}
	return filepath.Join(s.Dir, BrowserProfileDir)
}

// CDPPort resolves the harvest Chrome debug port: flag > env > default.
func CDPPort(flagPort string) int {
	if p := flagPort; p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			return n
		}
	}
	if env := os.Getenv("TEAMSCTL_CDP_PORT"); env != "" {
		if n, err := strconv.Atoi(env); err == nil && n > 0 {
			return n
		}
	}
	return DefaultCDPPort
}
