# Migration assessment
This project is focused to provide an service to run manage the assessments reports
which could provide a insights into VMware infrastructre and provide a suggestions to
migration to OpenShift Virtualization.

The project provide a service and an agent version 2. The service stores and previews assessments reports
as well as it can generate the Agent, which OVA image that can be imported to VMware environment.

The agent is responsible to collect the anonymous data from VMware environment.

## Documentation

**For the full user documentation, please visit: [OpenShift Migration Advisor Documentation](https://kubev2v.github.io/openshift-migration-advisor-docs/docs/)**

The documentation is continuously updated and provides comprehensive guidance for users.

## The data that are collected

```
Datastores:
 - free capacity
 - total capacity
 - type
Hosts:
 - number
 - status
Networks:
 - type
 - vlan ID
Clusters:
 - number
Datacenters:
 - number
General:
 - vCenter ID
VMs:
  - number
  - cpu cores
  - memory
  - disk count
  - disk size
  - operating system
  - status
  - properties to test if VM is migratable
```

## Architecture

### Flow chart
![Flow Diagram](doc/img/flow.svg)

## Contributing to the project

Konflux API and ISO builds on pushes to `main` and `stable` publish both `latest`
and `<release-branch>` tags. The release branch comes from the built
commit's `.github/release-config.txt`; for example, `release-0.30` produces
`migration-planner-api:release-0.30` and
`migration-planner-rhcos-iso:release-0.30`. Agent e2e CI selects these tags
using its own release configuration so both repositories use the same release
line. The API and ISO tags update independently as their builds finish.

Detailed documentation for developing and contributing to OpenShift Migration Advisor can be found in our [contribution guide](CONTRIBUTING.md).
