# ModemManager 1.24 died of SIGSEGV on the OnePlus 6T as its bearers
# connected (at boot, the IMS and data bearers at once; after airplane
# mode): on the reply to a netlink request (the data link up, its MTU) it
# called the request's callback after freeing the request (0001). And it
# aborts as it stops
# with a bearer connected on a modem of multiplexed bearers only, as the
# 6T's IPA modem is: the bearers counted outgrow the maximum it computes
# (0002). As SIM cards come and go the modem object is torn down and made
# anew, and signal handlers of the old one could run on freed memory (0003,
# 0004). These are on ModemManager's main branch after 1.24.2
# (39-oneplus-6t.md §14.20, §14.26). Not upstream: with a card in each of
# the 6T's slots, both active, the second slot's SIM was taken for the
# modem's while the session read the first's, and the modem was probed
# again every few seconds (0005, issue 664); a QRTR port was reset through
# a /dev file it does not have (0006). 0001 to 0004 and 0010 to 0012 go
# with OE's move to a release that has them; 0005 and 0006 stay until
# upstream mends the same.
# With the screen off every message on the 6T's QRTR channel is a wake-up
# event, so the modem should send only what matters (calls, SMS): the
# terse state of quick suspend/resume, extended to the bearers' WDS event
# reports (0007, 0008: merge request 1511, from a OnePlus 6), and set by
# phone-telephonyd at screen off through SIGUSR1, undone through SIGUSR2
# (0009, Kario's own; needs the systemd PACKAGECONFIG's suspend/resume
# support, phone-telephonyd checks that the signals are caught).
# The 6T's modem starts with its GNSS engine locked, and 1.24 never
# unlocks it: no NMEA, no fix, and no XTRA servers to read; upstream
# unlocks it at the modem's start (0010, 0011) and gives the engine the
# time when it asks (0012), as the main snapshot Nura runs does
# (39-oneplus-6t.md §14.30).
FILESEXTRAPATHS:prepend := "${THISDIR}/files:"
SRC_URI:append = " \
    file://0001-netlink-fix-use-after-free-calling-completion_fn-on-.patch \
    file://0002-base-manager-fix-cleanup-of-multiplexed-bearers.patch \
    file://0003-ifaces-fix-UAFs-in-signal-handlers-when-hot-unplugging.patch \
    file://0004-shared-qmi-fix-UAF-on-duplicate-list-configs-indications.patch \
    file://0005-shared-qmi-take-the-first-active-slot-as-the-primary-one.patch \
    file://0006-port-qmi-reset-a-QRTR-port-through-its-node.patch \
    file://0007-base-bearer-broadband-modem-add-terse-state-to-bearers.patch \
    file://0008-bearer-qmi-disable-WDS-event-reports-in-terse-state.patch \
    file://0009-main-set-the-modems-terse-on-SIGUSR1-sync-them-on-SIGUSR2.patch \
    file://0010-shared-qmi-lock-and-unlock-GPS-engine-when-starting-and-stopping.patch \
    file://0011-shared-qmi-unlock-location-engine-at-modem-start.patch \
    file://0012-shared-qmi-handle-inject-time-requests-from-the-modem.patch \
"
