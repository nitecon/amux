package process

import "context"

// UseLoginShellPath does nothing on Windows, where processes inherit the user's PATH.
func UseLoginShellPath(context.Context) {}
