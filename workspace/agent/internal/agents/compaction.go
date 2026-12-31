package agents

// ProjectBlock is the text about its project that the session name gets again after a compaction of
// its conversation, "" for a session that gets none. An error means it could not be told. Set once at
// boot; nil outside the Agent.
var ProjectBlock func(name string) (string, error)
