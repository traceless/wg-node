include $(TOPDIR)/rules.mk

PKG_NAME:=wg-node
PKG_VERSION:=0.6.10
PKG_RELEASE:=1

PKG_LICENSE:=MIT
PKG_MAINTAINER:=traceless

PKG_BUILD_DEPENDS:=golang/host
PKG_BUILD_PARALLEL:=1
PKG_BUILD_FLAGS:=no-mips16

# 包与 Go 源码同仓：直接从 feed 检出目录取源码，避免二次 clone 与 SHA 钉死。
# 本包只能作为 feed（feeds/wgnode）使用，不能单独拷贝到 package/ 下。
WG_SRC:=$(TOPDIR)/feeds/wgnode

GO_PKG:=github.com/traceless/wg-node
GO_PKG_BUILD_PKG:=$(GO_PKG)/cmd/wg-node

include $(INCLUDE_DIR)/package.mk
include $(TOPDIR)/feeds/packages/lang/golang/golang-package.mk

define Package/wg-node
  SECTION:=net
  CATEGORY:=Network
  TITLE:=WireGuard management daemon with built-in web UI
  URL:=https://github.com/traceless/wg-node
  DEPENDS:=+kmod-wireguard +kmod-nf-nat +kmod-nf-conntrack +nftables
endef

define Package/wg-node/description
 直接通过 netlink 管理内核 WireGuard 接口，自带 Web 面板（默认 7099 端口），
 不依赖 LuCI、netifd 与 UCI 配置。
endef

define Build/Prepare
	rm -rf $(PKG_BUILD_DIR)
	mkdir -p $(PKG_BUILD_DIR)
	$(CP) $(WG_SRC)/cmd $(PKG_BUILD_DIR)/
	$(CP) $(WG_SRC)/internal $(PKG_BUILD_DIR)/
	$(CP) $(WG_SRC)/web $(PKG_BUILD_DIR)/
	$(CP) $(WG_SRC)/go.mod $(WG_SRC)/go.sum $(PKG_BUILD_DIR)/
endef

define Package/wg-node/conffiles
/etc/config/wg-node
/etc/wg-node/config.json
endef

define Package/wg-node/install
	$(call GoPackage/Package/Install/Bin,$(1))
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) ./files/etc/config/wg-node $(1)/etc/config/wg-node
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/etc/init.d/wg-node $(1)/etc/init.d/wg-node
	$(INSTALL_DIR) $(1)/etc/hotplug.d/iface
	$(INSTALL_BIN) ./files/etc/hotplug.d/iface/90-wg-node $(1)/etc/hotplug.d/iface/90-wg-node
	$(INSTALL_DIR) $(1)/etc/wg-node
endef

# 开机链接常驻：是否启动由 /etc/config/wg-node 的 enabled 决定（镜像构建时写进 rootfs）。
define Package/wg-node/postinst
#!/bin/sh
if [ -n "$${IPKG_INSTROOT}" ]; then
	mkdir -p "$${IPKG_INSTROOT}/etc/rc.d"
	ln -sf ../init.d/wg-node "$${IPKG_INSTROOT}/etc/rc.d/S95wg-node"
	ln -sf ../init.d/wg-node "$${IPKG_INSTROOT}/etc/rc.d/K10wg-node"
else
	/etc/init.d/wg-node enable >/dev/null 2>&1 || true
	/etc/init.d/wg-node restart >/dev/null 2>&1 || true
fi
exit 0
endef

define Package/wg-node/postrm
#!/bin/sh
if [ -n "$${IPKG_INSTROOT}" ]; then
	rm -f "$${IPKG_INSTROOT}/etc/rc.d/S95wg-node" "$${IPKG_INSTROOT}/etc/rc.d/K10wg-node"
else
	/etc/init.d/wg-node disable >/dev/null 2>&1 || true
fi
exit 0
endef

$(eval $(call BuildPackage,wg-node))
