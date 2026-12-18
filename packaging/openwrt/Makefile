include $(TOPDIR)/rules.mk

PKG_NAME:=wg-node
PKG_VERSION:=0.3.0
PKG_RELEASE:=1
PKG_LICENSE:=MIT
PKG_MAINTAINER:=traceless

include $(INCLUDE_DIR)/package.mk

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
	mkdir -p $(PKG_BUILD_DIR)
endef

define Build/Compile
	# 二进制由 packaging/openwrt/build.sh 预先交叉编译到 files/usr/bin/wg-node
endef

define Package/wg-node/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) ./files/usr/bin/wg-node $(1)/usr/bin/wg-node
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/etc/init.d/wg-node $(1)/etc/init.d/wg-node
	$(INSTALL_DIR) $(1)/etc/hotplug.d/iface
	$(INSTALL_BIN) ./files/etc/hotplug.d/iface/90-wg-node $(1)/etc/hotplug.d/iface/90-wg-node
	$(INSTALL_DIR) $(1)/etc/wg-node
endef

$(eval $(call BuildPackage,wg-node))
