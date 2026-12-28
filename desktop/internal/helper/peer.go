package helper

// peerAllowed reports whether a Unix-socket peer uid is root or the
// installing GUI user.
func peerAllowed(peerUID, installingUID int) bool {
	return peerUID == 0 || (installingUID > 0 && peerUID == installingUID)
}
