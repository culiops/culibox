package health

// fdDir lists this process's open file descriptors.
const fdDir = "/proc/self/fd"

// fdSelf is how many of the listed descriptors are the listing's own: the
// opened directory (Go reads it with getdents on that fd).
const fdSelf = 1
