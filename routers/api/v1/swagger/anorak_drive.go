// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// DriveFile
// swagger:response DriveFile
type swaggerResponseDriveFile struct {
	// in:body
	Body api.DriveFile `json:"body"`
}

// DriveFolder
// swagger:response DriveFolder
type swaggerResponseDriveFolder struct {
	// in:body
	Body api.DriveFolder `json:"body"`
}

// DriveArtifactTask
// swagger:response DriveArtifactTask
type swaggerResponseDriveArtifactTask struct {
	// in:body
	Body api.DriveArtifactTask `json:"body"`
}

// DriveArtifactTaskList
// swagger:response DriveArtifactTaskList
type swaggerResponseDriveArtifactTaskList struct {
	// in:body
	Body []api.DriveArtifactTask `json:"body"`
}

// DriveDeletedFileList
// swagger:response DriveDeletedFileList
type swaggerResponseDriveDeletedFileList struct {
	// in:body
	Body []api.DriveDeletedFile `json:"body"`
}

// DriveFileList
// swagger:response DriveFileList
type swaggerResponseDriveFileList struct {
	// in:body
	Body []api.DriveFile `json:"body"`
}

// DriveStorage
// swagger:response DriveStorage
type swaggerResponseDriveStorage struct {
	// in:body
	Body api.DriveStorage `json:"body"`
}

// DriveStorageTest
// swagger:response DriveStorageTest
type swaggerResponseDriveStorageTest struct {
	// in:body
	Body api.DriveStorageTest `json:"body"`
}
