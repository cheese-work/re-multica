### runtime-machines-ui · Group web runtimes by physical machine

- **Status:** delivered
- **Verdict:** public
- **PR:** #594
- **Gap:** Upstream's legacy runtime list displays a single workload column and one runtime add action.
- **Reproduce:** Open Runtimes on desktop or mobile web. The imported UI shows Add runtime and the desktop CLI and Workload columns. The fork shows Add machine, CLIs, Running, Queued and Slots.
- **Approved design:** [Machines v1.2 direction A](https://github.com/cheese-work/re-multica/tree/cf0809cb068cb7fc74a6d61fa219612aed8ee9ab/design/runtimes-machines/approved)
- **Layout effects from #594:** The Machines header shows both counts, the Agents and Status columns follow the machine grid, and Cloud services follows the taller machine cards. Keep the Cloud services header and its controls.
- **Retire when:** Upstream groups daemons by physical host and displays running, queued and slot counts.
- **Rollback:** Revert the fork's machine view changes and remove its corresponding visual exceptions.
- **Upstream checked:** 88c2c27dfcafa429ed3a039a801a4921a18b630f 2027-01-01; nearest: https://github.com/multica-ai/multica/tree/88c2c27dfcafa429ed3a039a801a4921a18b630f/packages/views/runtimes; lacks: physical-machine grouping with these web columns
