package sqlexec

import "github.com/TheLoomLabs/zoidberg/sqlstep"

// The step types moved to sqlstep, so that MySQL and SQL Server processes
// don't compile the PostgreSQL driver; the names here are the same types, so
// code written against them still builds and mixes with sqlstep's.
var (
	_ *sqlstep.Step    = (*Step)(nil)
	_ sqlstep.Query    = Query{}
	_ sqlstep.Call     = Call{}
	_ *sqlstep.Fake    = (*Fake)(nil)
	_ sqlstep.Executor = Executor(nil)
	_ Executor         = sqlstep.Executor(nil)
	_ Executor         = (*DB)(nil)
	_ Executor         = (*Fake)(nil)
	_ Executor         = (*sqlstep.Fake)(nil)
	_ *sqlstep.Step    = Role("r", nil, "x")
	_ *sqlstep.Step    = Grant("g", nil, "x", "y")
)
