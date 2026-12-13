package gstinstall

import "os/exec"

// stopsWithItsChildren leaves cmd as it is: Windows has no install script
// (it unpacks GStreamer's packages), so nothing runs here.
func stopsWithItsChildren(*exec.Cmd) {}
