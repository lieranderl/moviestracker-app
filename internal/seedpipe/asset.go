package seedpipe

// AssetName is the name of seedpipe's archive for a platform in a release, as
// scripts/fetch-seedpipe.sh downloads it. It reports false for a platform
// Moviestracker does not run seedpipe on: seedpipe has builds for others, but
// only these archives hold its HLS worker.
func AssetName(version, goos, goarch string) (string, bool) {
	var platform, ext string
	switch {
	case goos == "darwin":
		platform, ext = "macos-universal", "tar.gz"
	case goos == "linux" && goarch == "amd64":
		platform, ext = "linux-x86_64", "tar.gz"
	case goos == "linux" && goarch == "arm64":
		platform, ext = "linux-aarch64", "tar.gz"
	case goos == "windows" && goarch == "amd64":
		platform, ext = "windows-x86_64", "zip"
	case goos == "windows" && goarch == "arm64":
		platform, ext = "windows-arm64", "zip"
	default:
		return "", false
	}
	return "seedpipe-" + version + "-" + platform + "." + ext, true
}
