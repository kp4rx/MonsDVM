package config

import "testing"

func TestUpdateDefaultsAndRepair(t *testing.T) {
	def := UpdateConfig{WaitIdle: true, Day: "sunday", Time: "04:00", TimeZone: "UTC"}
	for in, want := range map[string]UpdateConfig{
		`{}`:                             def, // a file from before there were updates
		`{"update":{}}`:                  def,
		`{"update":{"auto":true}}`:       {WaitIdle: true, Auto: true, Day: "sunday", Time: "04:00", TimeZone: "UTC"},
		`{"update":{"check":false}}`:     def, // from the first 0.9
		`{"update":{"wait_idle":false}}`: {Day: "sunday", Time: "04:00", TimeZone: "UTC"},
		`{"update":{"day":" Monday ","time":"4:30","time_zone":"America/Puerto_Rico","server":" https://a.example/ "}}`: {WaitIdle: true, Day: "monday", Time: "04:30", TimeZone: "America/Puerto_Rico", Server: "https://a.example"},
		`{"update":{"day":"someday","time":"25:00","time_zone":"Mars/Base"}}`:                                           def,
		`{"update":{"day":"","time":"","time_zone":"Local"}}`:                                                           def,
	} {
		got := loadString(t, in).Update
		if got != want {
			t.Errorf("%s: %+v", in, got)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestUpdateValidate(t *testing.T) {
	good := DefaultConfig().Update
	for name, change := range map[string]func(*UpdateConfig){
		"day": func(u *UpdateConfig) { u.Day = "Sunday" }, "no day": func(u *UpdateConfig) { u.Day = "" },
		"time": func(u *UpdateConfig) { u.Time = "4:00" }, "late": func(u *UpdateConfig) { u.Time = "24:00" },
		"zone": func(u *UpdateConfig) { u.TimeZone = "../etc/passwd" }, "no zone": func(u *UpdateConfig) { u.TimeZone = "" },
		"server": func(u *UpdateConfig) { u.Server = "nonsense" },
	} {
		u := good
		if change(&u); u.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, u)
		}
	}
	for s, ok := range map[string]bool{"https://a.example": true, "https://a.example/x": true, "http://127.0.0.1:80": true, "http://[::1]": true, "http://localhost": true,
		"http://a.example": false, "http://10.0.0.1": false, "https://u:p@a.example": false, "https://a.example?x": false, "ftp://a.example": false, "https://": false} {
		if (CheckUpdateServer(s) == nil) != ok {
			t.Errorf("%s: accepted %v", s, !ok)
		}
	}
}
