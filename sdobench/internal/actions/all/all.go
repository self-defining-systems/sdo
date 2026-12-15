// Package all registers every action. Import it for its side effect.
package all

import (
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/admissionmutator"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/admissionwebhook"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/applyobject"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/cgroupthrottle"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/connectionhold"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/deleteobject"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/fdlimit"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/httpcall"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/linkshape"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/loadshape"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/networkpolicy"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/patchconfigkey"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/patchedimage"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/patchfield"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/processsignal"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/restartpods"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/retagimage"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/shmfill"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/storestatement"
)
