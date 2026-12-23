/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Protect cluster worker instance types", func() {
	type referenceCase struct {
		consumerTable string
		data          string
	}

	insertFixture := func(ctx context.Context, typeTable string, fixture referenceCase) {
		GinkgoHelper()
		_, err := conn.Exec(ctx, `insert into `+typeTable+` (id, name, tenant, data)
			values ('worker-type', 'worker-type', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into `+fixture.consumerTable+` (id, name, tenant, data)
			values ('consumer', 'consumer', 'system', $1::jsonb)`, fixture.data)
		Expect(err).ToNot(HaveOccurred())
	}

	deleteType := func(ctx context.Context, table string) error {
		_, err := conn.Exec(ctx, `update `+table+` set deletion_timestamp = now() where id = 'worker-type'`)
		return err
	}

	expectInUse := func(err error) {
		GinkgoHelper()
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue())
		Expect(pgErr.Code).To(Equal("Z0003"))
	}

	// checkReferenceProtection verifies that a consumer blocks deletion until removed.
	checkReferenceProtection := func(ctx context.Context, typeTable string, fixture referenceCase) {
		GinkgoHelper()
		insertFixture(ctx, typeTable, fixture)
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		expectInUse(deleteType(ctx, typeTable))

		_, err := conn.Exec(ctx, `delete from `+fixture.consumerTable+` where id = 'consumer'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(deleteType(ctx, typeTable)).To(Succeed())
	}

	Describe("BareMetalInstanceType", func() {
		const typeTable = "bare_metal_instance_types"

		DescribeTable("protects references", func(ctx context.Context, fixture referenceCase) {
			checkReferenceProtection(ctx, typeTable, fixture)
		},
			Entry("cluster spec", referenceCase{
				consumerTable: "clusters",
				data: `{
					"spec": {
						"node_sets": {
							"workers": {"bare_metal": {"instance_type": {"id": "worker-type"}}}
						}
					}
				}`,
			}),
			Entry("cluster status", referenceCase{
				consumerTable: "clusters",
				data: `{
					"status": {
						"node_sets": {
							"workers": {"bare_metal": {"instance_type": {"id": "worker-type"}}}
						}
					}
				}`,
			}),
			Entry("cluster catalog locked policy", referenceCase{
				consumerTable: "cluster_catalog_items",
				data: `{
					"fields": {
						"node_sets": {
							"locked": {
								"items": {"workers": {"bare_metal": {"instance_type": {"id": "worker-type"}}}}
							}
						}
					}
				}`,
			}),
			Entry("cluster catalog editable default", referenceCase{
				consumerTable: "cluster_catalog_items",
				data: `{
					"fields": {
						"node_sets": {
							"editable": {
								"default_value": {
									"items": {"workers": {"bare_metal": {"instance_type": {"id": "worker-type"}}}}
								}
							}
						}
					}
				}`,
			}),
			Entry("bare-metal instance", referenceCase{
				consumerTable: "bare_metal_instances",
				data: `{
					"spec": {"instance_type": {"id": "worker-type"}}
				}`,
			}),
			Entry("bare-metal instance catalog locked policy", referenceCase{
				consumerTable: "bare_metal_instance_catalog_items",
				data: `{
					"fields": {
						"instance_type": {"locked": {"id": "worker-type"}}
					}
				}`,
			}),
			Entry("bare-metal instance catalog editable default", referenceCase{
				consumerTable: "bare_metal_instance_catalog_items",
				data: `{
					"fields": {
						"instance_type": {"editable": {"default_value": {"id": "worker-type"}}}
					}
				}`,
			}),
		)

		DescribeTable("allows deletion without matching references", func(ctx context.Context, fixture referenceCase) {
			insertFixture(ctx, typeTable, fixture)
			Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
			Expect(deleteType(ctx, typeTable)).To(Succeed())
		},
			Entry("cluster without node sets", referenceCase{
				consumerTable: "clusters",
				data:          `{}`,
			}),
			Entry("catalog without node sets", referenceCase{
				consumerTable: "cluster_catalog_items",
				data:          `{}`,
			}),
			Entry("cluster referencing another bare-metal type", referenceCase{
				consumerTable: "clusters",
				data: `{
					"spec": {
						"node_sets": {"workers": {"bare_metal": {"instance_type": {"id": "other-type"}}}}
					},
					"status": {
						"node_sets": {"workers": {"bare_metal": {"instance_type": {"id": "other-type"}}}}
					}
				}`,
			}),
			Entry("catalog locking another bare-metal type", referenceCase{
				consumerTable: "cluster_catalog_items",
				data: `{
					"fields": {
						"node_sets": {
							"locked": {
								"items": {"workers": {"bare_metal": {"instance_type": {"id": "other-type"}}}}
							}
						}
					}
				}`,
			}),
			Entry("virtual-machine workers referencing the same ID", referenceCase{
				consumerTable: "clusters",
				data: `{
					"spec": {
						"node_sets": {"workers": {"virtual_machine": {"instance_type": {"id": "worker-type"}}}}
					},
					"status": {
						"node_sets": {"workers": {"virtual_machine": {"instance_type": {"id": "worker-type"}}}}
					}
				}`,
			}),
		)
	})

	Describe("InstanceType", func() {
		const typeTable = "instance_types"

		DescribeTable("protects references", func(ctx context.Context, fixture referenceCase) {
			checkReferenceProtection(ctx, typeTable, fixture)
		},
			Entry("cluster spec", referenceCase{
				consumerTable: "clusters",
				data: `{
					"spec": {
						"node_sets": {
							"workers": {"virtual_machine": {"instance_type": {"id": "worker-type"}}}
						}
					}
				}`,
			}),
			Entry("cluster status", referenceCase{
				consumerTable: "clusters",
				data: `{
					"status": {
						"node_sets": {
							"workers": {"virtual_machine": {"instance_type": {"id": "worker-type"}}}
						}
					}
				}`,
			}),
			Entry("cluster catalog locked policy", referenceCase{
				consumerTable: "cluster_catalog_items",
				data: `{
					"fields": {
						"node_sets": {
							"locked": {
								"items": {"workers": {"virtual_machine": {"instance_type": {"id": "worker-type"}}}}
							}
						}
					}
				}`,
			}),
			Entry("cluster catalog editable default", referenceCase{
				consumerTable: "cluster_catalog_items",
				data: `{
					"fields": {
						"node_sets": {
							"editable": {
								"default_value": {
									"items": {"workers": {"virtual_machine": {"instance_type": {"id": "worker-type"}}}}
								}
							}
						}
					}
				}`,
			}),
			Entry("compute instance spec", referenceCase{
				consumerTable: "compute_instances",
				data: `{
					"spec": {"instance_type": {"id": "worker-type"}}
				}`,
			}),
			Entry("compute instance status", referenceCase{
				consumerTable: "compute_instances",
				data: `{
					"status": {"instance_type": {"id": "worker-type"}}
				}`,
			}),
			Entry("compute instance template", referenceCase{
				consumerTable: "compute_instance_templates",
				data: `{
					"spec_defaults": {"instance_type": {"id": "worker-type"}}
				}`,
			}),
			Entry("compute instance catalog locked policy", referenceCase{
				consumerTable: "compute_instance_catalog_items",
				data: `{
					"fields": {
						"instance_type": {"locked": {"id": "worker-type"}}
					}
				}`,
			}),
			Entry("compute instance catalog editable default", referenceCase{
				consumerTable: "compute_instance_catalog_items",
				data: `{
					"fields": {
						"instance_type": {"editable": {"default_value": {"id": "worker-type"}}}
					}
				}`,
			}),
		)

		DescribeTable("allows deletion without matching references", func(ctx context.Context, fixture referenceCase) {
			insertFixture(ctx, typeTable, fixture)
			Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
			Expect(deleteType(ctx, typeTable)).To(Succeed())
		},
			Entry("cluster without node sets", referenceCase{
				consumerTable: "clusters",
				data:          `{}`,
			}),
			Entry("catalog without node sets", referenceCase{
				consumerTable: "cluster_catalog_items",
				data:          `{}`,
			}),
			Entry("cluster referencing another virtual-machine type", referenceCase{
				consumerTable: "clusters",
				data: `{
					"spec": {
						"node_sets": {"workers": {"virtual_machine": {"instance_type": {"id": "other-type"}}}}
					},
					"status": {
						"node_sets": {"workers": {"virtual_machine": {"instance_type": {"id": "other-type"}}}}
					}
				}`,
			}),
			Entry("catalog defaulting another virtual-machine type", referenceCase{
				consumerTable: "cluster_catalog_items",
				data: `{
					"fields": {
						"node_sets": {
							"editable": {
								"default_value": {
									"items": {"workers": {"virtual_machine": {"instance_type": {"id": "other-type"}}}}
								}
							}
						}
					}
				}`,
			}),
			Entry("bare-metal workers referencing the same ID", referenceCase{
				consumerTable: "clusters",
				data: `{
					"spec": {
						"node_sets": {"workers": {"bare_metal": {"instance_type": {"id": "worker-type"}}}}
					},
					"status": {
						"node_sets": {"workers": {"bare_metal": {"instance_type": {"id": "worker-type"}}}}
					}
				}`,
			}),
		)

		It("retains compute instance status references until archival", func(ctx context.Context) {
			Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
			insertFixture(ctx, typeTable, referenceCase{
				consumerTable: "compute_instances",
				data: `{
					"status": {"instance_type": {"id": "worker-type"}}
				}`,
			})
			_, err := conn.Exec(ctx, `update compute_instances set deletion_timestamp = now() where id = 'consumer'`)
			Expect(err).ToNot(HaveOccurred())

			expectInUse(deleteType(ctx, typeTable))
		})
	})
})
