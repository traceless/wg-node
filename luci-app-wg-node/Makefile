# SPDX-License-Identifier: MIT

include $(TOPDIR)/rules.mk

LUCI_TITLE:=LuCI support for wg-node
LUCI_DESCRIPTION:=Manage the wg-node WireGuard daemon from LuCI: service control, listen address, token login and logs.
LUCI_DEPENDS:=+luci-base +wg-node
LUCI_PKGARCH:=all
LUCI_URL:=https://github.com/traceless/wg-node
LUCI_MAINTAINER:=traceless

PKG_LICENSE:=MIT

include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage - OpenWrt buildroot signature
