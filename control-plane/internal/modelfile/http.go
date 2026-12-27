package modelfile

import (
	"net/http"
	"time"
)

// HTTP talks to Hugging Face and Civitai. A real timeout because these are metadata
// calls on the admin path — the DOWNLOAD is the task's job and takes minutes, this takes
// milliseconds or it is broken.
var HTTP = &http.Client{Timeout: 20 * time.Second}
