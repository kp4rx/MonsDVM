package model

// UpdateStatus is the answer of GET /api/update (docs/remote-protocol.md).
// Times are Unix seconds.
type UpdateStatus struct {
	Supported   bool             `json:"supported"`
	Version     string           `json:"version"`
	State       string           `json:"state"` // "idle", "checking", "waiting", "downloading", "installing" or "restarting"
	Progress    int              `json:"progress"`
	Error       string           `json:"error"`
	CheckedAt   int64            `json:"checked_at"`
	Available   *UpdateAvailable `json:"available,omitempty"`
	Last        *UpdateResult    `json:"last,omitempty"`
	Settings    UpdateSettings   `json:"settings"`
	Notices     bool             `json:"notices"` // whether new releases are announced to this hotspot
	NextInstall int64            `json:"next_install,omitempty"`
	What        string           `json:"what,omitempty"` // "system" while State is about Alpine
	System      *SystemUpdate    `json:"system,omitempty"`
}

// SystemUpdate is about Alpine Linux on the SD card.
type SystemUpdate struct {
	Supported bool             `json:"supported"`
	Error     string           `json:"error,omitempty"` // why not
	Version   string           `json:"version"`         // "original" for the one of the image
	Alpine    string           `json:"alpine,omitempty"`
	Trial     bool             `json:"trial,omitempty"`
	Available *SystemAvailable `json:"available,omitempty"`
	Last      *UpdateResult    `json:"last,omitempty"`
}

type SystemAvailable struct {
	UpdateAvailable
	Alpine   string `json:"alpine"`
	Kernel   string `json:"kernel"`
	Security bool   `json:"security,omitempty"`
}

type UpdateAvailable struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	Notes   string `json:"notes"`
	Size    int64  `json:"size"`
}

type UpdateResult struct {
	From  string `json:"from"`
	To    string `json:"to"`
	At    int64  `json:"at"`
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

type UpdateSettings struct {
	Auto     bool   `json:"auto"`
	Day      string `json:"day"`
	Time     string `json:"time"`
	TimeZone string `json:"time_zone"`
	WaitIdle bool   `json:"wait_idle"`
}
