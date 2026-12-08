package supervisor

import "errors"

func lockDir(dir string) (func(), error) {
	return nil, errors.New("the supervisor does not run on windows")
}
