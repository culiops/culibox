package health

// fdDir lists this process's open file descriptors.
const fdDir = "/dev/fd"

// fdSelf is how many of the listed descriptors are the listing's own: the
// opened directory and the dup that fdopendir holds while Go reads it
// (inferred from Go's internal/poll/fd_opendir_darwin.go, not measured).
const fdSelf = 2
