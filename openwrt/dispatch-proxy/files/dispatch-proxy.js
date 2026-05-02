'use strict';
'require view';
'require form';
'require uci';
'require rpc';
'require ui';

const callInterfaceDump = rpc.declare({
	object: 'network.interface',
	method: 'dump',
	expect: { interface: [] }
});

const callRcInit = rpc.declare({
	object: 'rc',
	method: 'init',
	params: [ 'name', 'action' ],
	expect: { result: false }
});

const RU = {
	'Dispatch Proxy distributes TCP connections across selected internet links. Transparent mode works for the whole LAN without client configuration. Proxy mode is for applications where a proxy can be configured manually.': 'Dispatch Proxy распределяет TCP-соединения между выбранными интернет-каналами. Transparent работает для всей LAN без настройки клиентов. Proxy нужен программам, где прокси указывается вручную.',
	'Settings': 'Настройки',
	'Modes': 'Режимы',
	'Advanced': 'Дополнительно',
	'Enable module': 'Включить модуль',
	'Proxy for applications': 'Proxy для приложений',
	'HTTP/SOCKS proxy on the router. Use this when an application can be configured to use a proxy.': 'HTTP/SOCKS прокси на роутере. Используйте, если приложение умеет работать через прокси.',
	'Proxy port': 'Порт Proxy',
	'Proxy and Transparent must use different ports.': 'Proxy и Transparent должны использовать разные порты.',
	'Transparent for whole LAN': 'Transparent для всей LAN',
	'Automatically captures LAN client TCP traffic. PCs, phones and TV boxes do not need proxy settings.': 'Автоматически перехватывает TCP-трафик клиентов LAN. На телефонах, ПК и приставках прокси настраивать не нужно.',
	'Transparent port': 'Порт Transparent',
	'Use selected current connections': 'Использовать выбранные текущие подключения',
	'The daemon uses the IPv4 address of each checked interface as an outgoing dispatch channel.': 'Daemon сам берет IPv4-адрес выбранных интерфейсов и использует их как выходные каналы.',
	'Channels for dispatch': 'Каналы для dispatch',
	'Use': 'Использовать',
	'Interface': 'Интерфейс',
	'Connection': 'Подключение',
	'IPv4': 'IPv4',
	'Gateway': 'Шлюз',
	'State': 'Состояние',
	'active': 'активно',
	'No active IPv4 connections are available for dispatch.': 'Нет активных подключений с IPv4, которые можно использовать.',
	'Check the phones, USB modems, Wi-Fi WAN links, or other connections that Dispatch Proxy should use for outbound connections.': 'Отметьте телефоны, USB-модемы, Wi-Fi WAN или другие подключения, которые Dispatch Proxy должен использовать для исходящих соединений.',
	'Listen address': 'Адрес прослушивания',
	'Phone interface name prefixes': 'Имена интерфейсов телефонов',
	'Comma-separated. Usually does not need to be changed.': 'Через запятую. Обычно менять не нужно.',
	'Exclude interfaces': 'Исключить интерфейсы',
	'Comma-separated. LAN, loopback, VPN and virtual interfaces should be listed here.': 'Через запятую. LAN, loopback, VPN и виртуальные интерфейсы сюда.',
	'Usually disabled. This mode is only for plain TCP forwarding: each accepted connection is forwarded to a configured backend host:port. It is not needed for internet sharing through phones.': 'Обычно выключено. Этот режим нужен только если вы хотите не proxy/transparent, а простую TCP-пересылку: каждое входящее соединение отправляется на заранее заданный backend host:port. Для раздачи интернета через телефоны этот режим не нужен.',
	'Manual IP channels': 'Ручные IP-каналы',
	'Leave this empty if the selected current connections work. Add entries manually only when the needed channel does not appear in the table above.': 'Оставьте пустым, если выбранные текущие подключения работают. Добавляйте вручную только если нужный канал не появился в таблице выше.',
	'Enabled': 'Вкл.',
	'Channel IP': 'IP канала',
	'Weight': 'Вес',
	'Settings were saved, but the service could not be restarted: ': 'Настройки сохранены, но сервис не удалось перезапустить: '
};

function currentLanguage() {
	let lang = (uci.get('luci', 'main', 'lang') || '').toLowerCase();
	if (!lang || lang == 'auto')
		lang = ((document.documentElement && document.documentElement.lang) || navigator.language || '').toLowerCase();
	return lang;
}

function T(text) {
	return currentLanguage().indexOf('ru') == 0 ? (RU[text] || text) : text;
}

function getIPv4(iface) {
	let addrs = iface['ipv4-address'] || [];
	return addrs.length ? '%s/%s'.format(addrs[0].address, addrs[0].mask) : '';
}

function getGateway(iface) {
	let routes = iface.route || [];
	for (let i = 0; i < routes.length; i++)
		if (routes[i].target == '0.0.0.0' && routes[i].mask == 0)
			return routes[i].nexthop || '';
	return '';
}

function isUsableInterface(iface) {
	let dev = iface.l3_device || iface.device || '';
	if (!iface.up || !dev || !getIPv4(iface))
		return false;
	if (dev == 'lo' || dev == 'br-lan' || dev.indexOf('br-') == 0)
		return false;
	return true;
}

function usableInterfaces(ifaces) {
	return (ifaces || []).filter(isUsableInterface).sort(function(a, b) {
		return (a.l3_device || a.device || '').localeCompare(b.l3_device || b.device || '');
	});
}

const InterfaceSelect = form.Value.extend({
	renderWidget: function(section_id, option_index, cfgvalue) {
		let ifaces = this.ifaces || [];
		let selected = L.toArray((cfgvalue != null) ? cfgvalue : this.default);

		if (!selected.length)
			selected = ifaces.map(function(iface) {
				return iface.l3_device || iface.device || '';
			});

		if (!ifaces.length)
			return E('em', {}, T('No active IPv4 connections are available for dispatch.'));

		let headerStyle = 'border: 1px solid #555; padding: 8px;';
		let cellStyle = 'border: 1px solid #444; padding: 8px;';
		let rows = [
			E('tr', {}, [
				E('th', { 'style': 'width: 8%; text-align: center; ' + headerStyle }, T('Use')),
				E('th', { 'style': headerStyle }, T('Interface')),
				E('th', { 'style': headerStyle }, T('Connection')),
				E('th', { 'style': headerStyle }, T('IPv4')),
				E('th', { 'style': headerStyle }, T('Gateway')),
				E('th', { 'style': headerStyle }, T('State'))
			])
		];

		ifaces.forEach(function(iface) {
			let dev = iface.l3_device || iface.device || '';
			let checked = selected.indexOf(dev) >= 0;

			rows.push(E('tr', {}, [
				E('td', { 'style': 'text-align: center; ' + cellStyle }, [
					E('input', {
						'type': 'checkbox',
						'data-dispatch-interface': dev,
						'checked': checked ? 'checked' : null
					})
				]),
				E('td', { 'style': cellStyle + ' font-weight: 600;' }, dev),
				E('td', { 'style': cellStyle }, iface.interface || '-'),
				E('td', { 'style': cellStyle }, getIPv4(iface) || '-'),
				E('td', { 'style': cellStyle }, getGateway(iface) || '-'),
				E('td', { 'style': cellStyle }, iface.up ? T('active') : '-')
			]));
		});

		return E('div', { 'id': this.cbid(section_id) }, [
			E('table', {
				'style': 'width: 100%; border-collapse: collapse; margin: 6px 0 10px 0;'
			}, rows),
			E('div', { 'class': 'cbi-value-description' }, T('Check the phones, USB modems, Wi-Fi WAN links, or other connections that Dispatch Proxy should use for outbound connections.'))
		]);
	},

	formvalue: function(section_id) {
		let node = document.getElementById(this.cbid(section_id));
		let values = [];

		if (!node)
			return values;

		node.querySelectorAll('input[data-dispatch-interface]').forEach(function(input) {
			if (input.checked)
				values.push(input.getAttribute('data-dispatch-interface'));
		});

		return values;
	},

	write: function(section_id, value) {
		uci.set('dispatch-proxy', section_id, 'selected_interfaces', L.toArray(value));
	},

	remove: function(section_id) {
		uci.unset('dispatch-proxy', section_id, 'selected_interfaces');
	}
});

return view.extend({
	load: function() {
		return Promise.all([
			uci.load('dispatch-proxy'),
			uci.load('luci'),
			callInterfaceDump()
		]);
	},

	render: function(data) {
		let m, s, o;
		let ifaces = usableInterfaces(data[2]);

		m = new form.Map(
			'dispatch-proxy',
			'Dispatch Proxy',
			T('Dispatch Proxy distributes TCP connections across selected internet links. Transparent mode works for the whole LAN without client configuration. Proxy mode is for applications where a proxy can be configured manually.')
		);

		m.on_after_apply = function() {
			return callRcInit('dispatch-proxy', 'restart').then(function() {
				return callRcInit('firewall', 'reload');
			}).catch(function(err) {
				ui.addNotification(null, E('p', {}, T('Settings were saved, but the service could not be restarted: ') + err.message), 'warning');
			});
		};

		s = m.section(form.NamedSection, 'main', 'dispatch-proxy', T('Settings'));
		s.addremove = false;
		s.tab('modes', T('Modes'));
		s.tab('advanced', T('Advanced'));

		o = s.taboption('modes', form.Flag, 'enabled', T('Enable module'));
		o.default = o.enabled;
		o.rmempty = false;

		o = s.taboption('modes', form.Flag, 'proxy_enabled', T('Proxy for applications'));
		o.description = T('HTTP/SOCKS proxy on the router. Use this when an application can be configured to use a proxy.');
		o.default = o.enabled;
		o.rmempty = false;
		o.depends('enabled', '1');

		o = s.taboption('modes', form.Value, 'proxy_port', T('Proxy port'));
		o.datatype = 'port';
		o.placeholder = '8080';
		o.default = '8080';
		o.rmempty = false;
		o.depends('proxy_enabled', '1');
		o.validate = function(section_id, value) {
			let transparentEnabled = uci.get('dispatch-proxy', 'main', 'transparent_enabled');
			let transparentPort = uci.get('dispatch-proxy', 'main', 'transparent_port') || '8081';
			if (transparentEnabled == '1' && value == transparentPort)
				return T('Proxy and Transparent must use different ports.');
			return true;
		};

		o = s.taboption('modes', form.Flag, 'transparent_enabled', T('Transparent for whole LAN'));
		o.description = T('Automatically captures LAN client TCP traffic. PCs, phones and TV boxes do not need proxy settings.');
		o.default = o.disabled;
		o.rmempty = false;
		o.depends('enabled', '1');

		o = s.taboption('modes', form.Value, 'transparent_port', T('Transparent port'));
		o.datatype = 'port';
		o.placeholder = '8081';
		o.default = '8081';
		o.rmempty = false;
		o.depends('transparent_enabled', '1');
		o.validate = function(section_id, value) {
			let proxyEnabled = uci.get('dispatch-proxy', 'main', 'proxy_enabled');
			let proxyPort = uci.get('dispatch-proxy', 'main', 'proxy_port') || '8080';
			if (proxyEnabled == '1' && value == proxyPort)
				return T('Proxy and Transparent must use different ports.');
			return true;
		};

		o = s.taboption('modes', form.Flag, 'auto_interfaces', T('Use selected current connections'));
		o.description = T('The daemon uses the IPv4 address of each checked interface as an outgoing dispatch channel.');
		o.default = o.enabled;
		o.rmempty = false;

		o = s.taboption('modes', InterfaceSelect, 'selected_interfaces', T('Channels for dispatch'));
		o.ifaces = ifaces;
		o.depends('auto_interfaces', '1');

		o = s.taboption('advanced', form.Value, 'listen_addr', T('Listen address'));
		o.datatype = 'ip4addr';
		o.placeholder = '0.0.0.0';
		o.default = '0.0.0.0';
		o.rmempty = false;

		o = s.taboption('advanced', form.Value, 'include_prefixes', T('Phone interface name prefixes'));
		o.description = T('Comma-separated. Usually does not need to be changed.');
		o.placeholder = 'usb,rndis,wwan,eth,enx';
		o.default = 'usb,rndis,wwan,eth,enx';
		o.rmempty = false;

		o = s.taboption('advanced', form.Value, 'exclude_prefixes', T('Exclude interfaces'));
		o.description = T('Comma-separated. LAN, loopback, VPN and virtual interfaces should be listed here.');
		o.placeholder = 'lo,br-,docker,veth,tun,tap,wg';
		o.default = 'lo,br-,docker,veth,tun,tap,wg,br-';
		o.rmempty = false;

		o = s.taboption('advanced', form.Flag, 'tunnel_mode', 'Tunnel mode');
		o.description = T('Usually disabled. This mode is only for plain TCP forwarding: each accepted connection is forwarded to a configured backend host:port. It is not needed for internet sharing through phones.');
		o.default = o.disabled;
		o.rmempty = false;

		s = m.section(form.GridSection, 'backend', T('Manual IP channels'));
		s.description = T('Leave this empty if the selected current connections work. Add entries manually only when the needed channel does not appear in the table above.');
		s.addremove = true;
		s.anonymous = true;
		s.sortable = true;
		s.nodescriptions = true;

		o = s.option(form.Flag, 'enabled', T('Enabled'));
		o.default = o.enabled;
		o.editable = true;

		o = s.option(form.Value, 'address', T('Channel IP'));
		o.datatype = 'ip4addr';
		o.placeholder = '192.168.42.129';
		o.rmempty = false;
		o.editable = true;

		o = s.option(form.Value, 'weight', T('Weight'));
		o.datatype = 'uinteger';
		o.placeholder = '1';
		o.default = '1';
		o.editable = true;

		return m.render();
	}
});
