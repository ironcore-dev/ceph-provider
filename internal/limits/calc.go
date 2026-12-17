// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package limits

import (
	"github.com/ironcore-dev/ceph-provider/api"
)

func Calculate(iops, tps int64, burstFactor, burstDurationInSeconds int64) api.Limits {
	limits := map[api.LimitType]int64{}

	//TODO: scaling dependent on size
	var scale int64 = 1

	//IOPS
	iops = iops * scale
	limits[api.IOPSLimit] = iops
	limits[api.ReadIOPSLimit] = iops
	limits[api.WriteIOPSLimit] = iops

	iopsBurstLimit := burstFactor * iops
	limits[api.IOPSBurstLimit] = iopsBurstLimit
	limits[api.ReadIOPSBurstLimit] = iopsBurstLimit
	limits[api.WriteIOPSBurstLimit] = iopsBurstLimit

	limits[api.IOPSBurstDurationLimit] = burstDurationInSeconds

	//TPS
	tps = tps * scale
	limits[api.BPSLimit] = tps
	limits[api.ReadBPSLimit] = tps
	limits[api.WriteBPSLimit] = tps

	tpsBurstLimit := burstFactor * tps
	limits[api.BPSBurstLimit] = tpsBurstLimit
	limits[api.ReadBPSBurstLimit] = tpsBurstLimit
	limits[api.WriteBPSBurstLimit] = tpsBurstLimit

	limits[api.BPSBurstDurationLimit] = burstDurationInSeconds

	return limits
}

func CalculateV2(iops, tps int64, burstFactor, burstDurationInSeconds int64) api.Limits {
	limits := map[api.LimitType]int64{}

	var scale int64 = 1

	iops = iops * scale
	limits[api.IOPSLimit] = iops
	limits[api.ReadIOPSLimit] = iops
	limits[api.WriteIOPSLimit] = iops

	iopsBurstLimit := burstFactor * iops
	limits[api.IOPSBurstLimit] = iopsBurstLimit
	limits[api.ReadIOPSBurstLimit] = iopsBurstLimit
	limits[api.WriteIOPSBurstLimit] = iopsBurstLimit

	limits[api.IOPSBurstDurationLimit] = burstDurationInSeconds

	tps = tps * scale
	limits[api.BPSLimit] = tps
	limits[api.ReadBPSLimit] = tps
	limits[api.WriteBPSLimit] = tps

	tpsBurstLimit := burstFactor * tps
	limits[api.BPSBurstLimit] = tpsBurstLimit
	limits[api.ReadBPSBurstLimit] = tpsBurstLimit
	limits[api.WriteBPSBurstLimit] = tpsBurstLimit

	limits[api.BPSBurstDurationLimit] = burstDurationInSeconds

	return limits
}
