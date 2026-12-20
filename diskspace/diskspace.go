// Package diskspace reports how much room a file system has left.
package diskspace

// Capacity returns the bytes still free to this process and the size of the
// file system holding directory. Both are 0 when the platform cannot say.
func Capacity(directory string) (free, total int64) { return capacity(directory) }
