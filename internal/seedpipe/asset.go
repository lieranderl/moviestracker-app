package seedpipe

// AssetName is the name of seedpipe's HLS archive for a platform in a
// release, as scripts/fetch-seedpipe.sh downloads it. It reports false when
// seedpipe publishes no build for the platform.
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
	return "seedpipe-" + version + "-" + platform + "-hls." + ext, true
}
