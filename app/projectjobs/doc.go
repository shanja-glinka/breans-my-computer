// Package projectjobs keeps the long commands of "workcore project" (D-223): the installation of the dependencies of a copy, the
// run of a script the project names and the look at a page of the project. A command of an agent only puts a job into the store
// and reads it; the work core starts one process for each job, beside the turns, never two for one copy. What a job does is the
// business of a [Worker].
package projectjobs
