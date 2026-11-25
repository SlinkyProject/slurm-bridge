// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	"github.com/SlinkyProject/slurm-client/pkg/client/token"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/externaljobinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
)

type duplicateBenchTransport []byte

func (body duplicateBenchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
}

// Compare only conflict discovery, with identical ownership grouping and the
// production informer. Live cancellation and initial cache population are untimed.
func BenchmarkDuplicateDiscovery(b *testing.B) {
	var jobs []api.V0044JobInfo
	for n := range 4220 {
		name, members := fmt.Sprintf("job-%d", n), 1
		if n < 2 {
			name, members = "duplicate", 2048
		} else if n%10 == 0 {
			members = 64
		}
		info := externaljobinfo.ExternalJobInfo{PodGroup: &externaljobinfo.GroupIdentity{APIGroup: "scheduling.k8s.io", Kind: "PodGroup", Namespace: "bench", Name: name, UID: types.UID(name)}}
		for m := range members {
			info.Pods = append(info.Pods, fmt.Sprintf("bench/%s-%d/uid-%d", name, m, m))
		}
		jobs = append(jobs, api.V0044JobInfo{JobId: ptr.To(int32(n + 1)), AdminComment: ptr.To(info.ToString()), JobState: ptr.To([]api.V0044JobInfoJobState{api.V0044JobInfoJobStatePENDING})})
	}
	body, err := json.Marshal(map[string]any{"jobs": jobs})
	if err != nil {
		b.Fatal(err)
	}
	c, err := slurmclient.NewClient(&slurmclient.Config{Server: "http://slurm.test", TokenProvider: token.StaticProvider("test"), HTTPClient: &http.Client{Transport: duplicateBenchTransport(body)}}, &slurmclient.ClientOptions{CacheSyncPeriod: time.Hour})
	if err != nil {
		b.Fatal(err)
	}
	i := c.GetInformer(api.ObjectTypeV0044JobInfo)
	if _, err := slurmjob.NewPodIndex(c, i); err != nil {
		b.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); i.Run(stop) }()
	b.Cleanup(func() { close(stop); <-done })
	if err := wait.PollUntilContextTimeout(b.Context(), time.Millisecond, 5*time.Second, true, func(_ context.Context) (bool, error) { return i.HasStarted(), nil }); err != nil {
		b.Fatal(err)
	}
	if err := i.List(b.Context(), &api.V0044JobInfoObjectList{}, &slurmclient.ListOptions{RefreshCache: true}); err != nil {
		b.Fatal(err)
	}
	info := externaljobinfo.ExternalJobInfo{}
	if err := externaljobinfo.ParseIntoExternalJobInfo(jobs[0].AdminComment, &info); err != nil {
		b.Fatal(err)
	}
	key := info.PodGroup.Key()
	for _, indexed := range []bool{false, true} {
		b.Run(fmt.Sprintf("indexed=%t", indexed), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var candidates []api.V0044JobInfo
				if indexed {
					var err error
					candidates, err = slurmjob.IndexedAllocationConflicts(b.Context(), i, sets.New(key))
					if err != nil {
						b.Fatal(err)
					}
					if len(candidates) != 2 {
						b.Fatal("copied unrelated jobs")
					}
				} else {
					out := &api.V0044JobInfoObjectList{}
					if err := i.List(b.Context(), out); err != nil {
						b.Fatal(err)
					}
					candidates = out.Items
				}
				if len(groupAllocations(candidates)[key]) != 2 {
					b.Fatal("lost duplicate")
				}
			}
		})
	}
}
