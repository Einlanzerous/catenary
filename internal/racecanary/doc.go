// Package racecanary holds one deliberately racy test, behind the racecanary
// build tag, so that verify.sh can prove its race-detector lane (CANT-136)
// still catches a race. It is never part of an ordinary build or test run.
package racecanary
