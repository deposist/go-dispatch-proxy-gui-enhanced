include $(TOPDIR)/rules.mk

PKG_NAME:=dispatch-proxy
PKG_VERSION:=1.3.0
PKG_RELEASE:=1

PKG_BUILD_DIR:=$(BUILD_DIR)/$(PKG_NAME)-$(PKG_VERSION)
PKG_BUILD_DEPENDS:=golang/host
PKG_MAKEFILE_DIR:=$(dir $(lastword $(MAKEFILE_LIST)))
PKG_SOURCE_DIR:=$(realpath $(PKG_MAKEFILE_DIR)/../..)
PKG_FILES_DIR:=$(PKG_MAKEFILE_DIR)/files

GO_PKG:=dispatch-proxy-gui
GO_PKG_BUILD_PKG:=.
GO_PKG_BUILD_BIN:=dispatch-proxy
GO_PKG_LDFLAGS_X:=
GO_PKG_TAGS:=openwrt

include $(INCLUDE_DIR)/package.mk
include $(TOPDIR)/feeds/packages/lang/golang/golang-package.mk

define Package/dispatch-proxy
  SECTION:=net
  CATEGORY:=Network
  TITLE:=Connection-level HTTP/SOCKS dispatcher for OpenWrt
  DEPENDS:=$(GO_ARCH_DEPENDS) +ca-bundle
endef

define Package/dispatch-proxy/description
  HTTP, SOCKS4, SOCKS4a and SOCKS5 proxy daemon that dispatches outbound TCP
  connections across selected local WAN interfaces, including USB-tethered phones.
endef

define Build/Prepare
	$(call Build/Prepare/Default)
	$(CP) $(PKG_SOURCE_DIR)/*.go $(PKG_BUILD_DIR)/
	$(CP) $(PKG_MAKEFILE_DIR)/go.mod.openwrt $(PKG_BUILD_DIR)/go.mod
endef

define Package/dispatch-proxy/conffiles
/etc/config/dispatch-proxy
endef

define Package/dispatch-proxy/install
	$(call GoPackage/Package/Install/Bin,$(1))
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) $(PKG_FILES_DIR)/dispatch-proxy.config $(1)/etc/config/dispatch-proxy
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) $(PKG_FILES_DIR)/dispatch-proxy.init $(1)/etc/init.d/dispatch-proxy
	$(INSTALL_DIR) $(1)/etc/hotplug.d/iface
	$(INSTALL_BIN) $(PKG_FILES_DIR)/90-dispatch-proxy $(1)/etc/hotplug.d/iface/90-dispatch-proxy
	$(INSTALL_DIR) $(1)/www/luci-static/resources/view
	$(INSTALL_DATA) $(PKG_FILES_DIR)/dispatch-proxy.js $(1)/www/luci-static/resources/view/dispatch-proxy.js
	$(INSTALL_DIR) $(1)/usr/share/luci/menu.d
	$(INSTALL_DATA) $(PKG_FILES_DIR)/luci-app-dispatch-proxy.json $(1)/usr/share/luci/menu.d/luci-app-dispatch-proxy.json
	$(INSTALL_DIR) $(1)/usr/share/rpcd/acl.d
	$(INSTALL_DATA) $(PKG_FILES_DIR)/luci-app-dispatch-proxy.acl.json $(1)/usr/share/rpcd/acl.d/luci-app-dispatch-proxy.json
endef

$(eval $(call GoBinPackage,dispatch-proxy))
$(eval $(call BuildPackage,dispatch-proxy))
