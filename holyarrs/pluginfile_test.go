package holyarrs

import (
	"encoding/json"
	"testing"
)

// A track slot as HolyArrs 1.3.18+ sends it to a plugin whose granted
// folder holds the file (discover.AddPluginFiles): plugin_file, and file
// as mediafiles.File with its Library path trimmed (Go field names, no
// JSON tags). Synthetic values in the 1.3.32 shape.
func TestSlotPluginFile(t *testing.T) {
	const raw = `{"id":501,"version":"Main","version_id":42,"state":"in_library","state_label":"In the Library","good_enough":true,
	"file_id":70001,
	"file":{"ID":70001,"SlotIDs":[501],"VersionID":42,"RelativePath":"","Size":31415926,"Quality":{"audio":"FLAC"},"Languages":null,"Origin":"imported","State":"present"},
	"plugin_file":{"folder":"music","path":"Lab Lanterns/2025 - Small Hours/01 - Morning Bell.flac"}}`
	var s Slot
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	if s.PluginFile == nil || s.PluginFile.Folder != "music" || s.PluginFile.Path != "Lab Lanterns/2025 - Small Hours/01 - Morning Bell.flac" {
		t.Fatalf("plugin_file: %+v", s.PluginFile)
	}
	if s.File == nil || s.File.Size != 31415926 {
		t.Fatalf("file: %+v", s.File)
	}
	// 1.3.6-1.3.17, or a file outside the granted folders: neither field
	var old Slot
	if err := json.Unmarshal([]byte(`{"id":1,"file_id":2,"state":"in_library"}`), &old); err != nil || old.PluginFile != nil || old.File != nil {
		t.Fatalf("%v %+v", err, old)
	}
}
